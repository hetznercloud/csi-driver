package volumes

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moby/buildkit/frontend/dockerfile/shell"
	"k8s.io/mount-utils"
	"k8s.io/utils/exec"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

const (
	DefaultFSType = "ext4"
	// XFSDefaultConfigPath is the oldest Linux Version available from `xfsprogs`. If this becomes unavailable, we need to increase it to the next lowest version and announce the change in the Release Notes.
	XFSDefaultConfigPath = "/usr/share/xfsprogs/mkfs/lts_4.19.conf"
)

// MountOpts specifies options for mounting a volume.
type MountOpts struct {
	BlockVolume          bool
	FSType               string
	Readonly             bool
	Additional           []string // Additional mount options/flags passed to /bin/mount
	EncryptionPassphrase string
	EncryptionFormatOpts LUKSFormatOpts
	EncryptionOpenOpts   LUKSOpenOpts
	FsFormatOptions      string
}

// MountService mounts volumes.
type MountService interface {
	Publish(ctx context.Context, targetPath string, devicePath string, volumeID string, opts MountOpts) error
	Unpublish(ctx context.Context, targetPath string) error
	PathExists(path string) (bool, error)
}

// LinuxMountService mounts volumes on a Linux system.
type LinuxMountService struct {
	logger     *slog.Logger
	mounter    *mount.SafeFormatAndMount
	cryptSetup *CryptSetup
}

func NewLinuxMountService(logger *slog.Logger) *LinuxMountService {
	return &LinuxMountService{
		logger: logger,
		mounter: &mount.SafeFormatAndMount{
			Interface: mount.New(""),
			Exec:      exec.New(),
		},
		cryptSetup: NewCryptSetup(logger),
	}
}

func (s *LinuxMountService) Publish(ctx context.Context, targetPath string, devicePath string, volumeID string, opts MountOpts) error {
	luksDeviceName := GenerateLUKSDeviceName(devicePath)

	// Ensure device is ready. Otherwise, `blkid` might return exit code 2,
	// which is the same exit code as for an unformatted device.
	devicePath, err := s.waitDeviceReady(ctx, devicePath, volumeID)
	if err != nil {
		return fmt.Errorf("device not ready: %w", err)
	}

	isMountPoint, err := s.mounter.IsMountPoint(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			isMountPoint = false
		} else {
			return err
		}
	}
	if isMountPoint {
		return nil
	}

	var mountOptions []string

	targetPathPermissions := os.FileMode(0o750)
	if opts.BlockVolume {
		mountOptions = append(mountOptions, "bind")
		if err := os.MkdirAll(filepath.Dir(targetPath), targetPathPermissions); err != nil {
			return err
		}

		mountFilePermissions := os.FileMode(0o660)
		mountFile, err := os.OpenFile(targetPath, os.O_CREATE, mountFilePermissions)
		if err != nil {
			return err
		}
		err = mountFile.Close()
		if err != nil {
			return err
		}
	} else {
		if opts.FSType == "" {
			// BlockVolume is created without file system, setting a default does not make sense
			opts.FSType = DefaultFSType
		}
		if err := os.MkdirAll(targetPath, targetPathPermissions); err != nil {
			return err
		}
	}

	if opts.Readonly {
		mountOptions = append(mountOptions, "ro")
	}

	if opts.EncryptionPassphrase != "" {
		existingFSType, err := s.mounter.GetDiskFormat(devicePath)
		if err != nil {
			return fmt.Errorf("unable to detect existing disk format of %s: %w", devicePath, err)
		}
		if existingFSType == "" {
			if opts.Readonly {
				return fmt.Errorf("cannot publish unformatted disk %s in read-only mode", devicePath)
			}
			if err = s.cryptSetup.Format(ctx, devicePath, opts.EncryptionPassphrase, opts.EncryptionFormatOpts); err != nil {
				return err
			}
		} else if existingFSType != "crypto_LUKS" {
			return fmt.Errorf("requested encrypted volume, but disk %s already is formatted with %s", devicePath, existingFSType)
		}
		if err := s.cryptSetup.Open(
			ctx,
			devicePath,
			luksDeviceName,
			opts.EncryptionPassphrase,
			opts.EncryptionOpenOpts,
		); err != nil {
			return err
		}
		luksDevicePath := GenerateLUKSDevicePath(luksDeviceName)
		devicePath = luksDevicePath
	}

	s.logger.Info(
		"publishing volume",
		"volume-id", volumeID,
		"target-path", targetPath,
		"device-path", devicePath,
		"fs-type", opts.FSType,
		"block-volume", opts.BlockVolume,
		"readonly", opts.Readonly,
		"mount-options", strings.Join(mountOptions, ", "),
		"encrypted", opts.EncryptionPassphrase != "",
	)

	if opts.BlockVolume {
		return s.mounter.MountSensitive(devicePath, targetPath, opts.FSType, mountOptions, opts.Additional)
	}

	formatOptions := make([]string, 0)

	if opts.FsFormatOptions != "" {
		lexer := shell.NewLex('\\')
		formatOptions, err = lexer.ProcessWords(opts.FsFormatOptions, shell.EnvsFromSlice([]string{}))
		if err != nil {
			return err
		}
	} else if opts.FSType == "xfs" {
		formatOptions = append(formatOptions, "-c", fmt.Sprintf("options=%s", XFSDefaultConfigPath))
	}

	return s.mounter.FormatAndMountSensitiveWithFormatOptions(devicePath, targetPath, opts.FSType, mountOptions, opts.Additional, formatOptions)
}

func (s *LinuxMountService) waitDeviceReady(ctx context.Context, devicePath string, volumeID string) (string, error) {
	const maxRetries = 7
	backoffFunc := hcloud.ExponentialBackoffWithOpts(hcloud.ExponentialBackoffOpts{
		Base:       time.Millisecond * 50,
		Multiplier: 2.0,
		Cap:        500 * time.Millisecond,
	})

	var err error
	for i := range maxRetries {
		var resolved string
		resolved, err = resolveVolumeDevice(devicePath, volumeID)
		switch {
		case err == nil:
			return resolved, nil
		case errors.Is(err, errDeviceMismatch):
			s.logger.Warn("device path resolves to another volume, waiting for udev", "volume-id", volumeID, "err", err)
		case errors.Is(err, fs.ErrNotExist):
			s.logger.Debug("device not ready yet", "volume-id", volumeID, "err", err)
		default:
			return "", err
		}

		if i == maxRetries-1 {
			break
		}

		select {
		case <-ctx.Done():
			return "", fmt.Errorf("wait for device: %w: %w", err, ctx.Err())
		case <-time.After(backoffFunc(i)):
		}
	}

	return "", err
}

func (s *LinuxMountService) Unpublish(ctx context.Context, targetPath string) error {
	devicePath, _, err := mount.GetDeviceNameFromMount(mount.New(""), targetPath)
	if err != nil {
		return fmt.Errorf("failed to determine mount path for %s: %w", targetPath, err)
	}

	s.logger.Info(
		"unpublishing volume",
		"target-path", targetPath,
		"device-path", devicePath,
	)

	if err := mount.CleanupMountPoint(targetPath, s.mounter, true); err != nil {
		return err
	}

	luksDeviceName := GenerateLUKSDeviceName(devicePath)

	return s.cryptSetup.Close(ctx, luksDeviceName)
}

func (s *LinuxMountService) PathExists(path string) (bool, error) {
	return mount.PathExists(path)
}
