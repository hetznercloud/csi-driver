package driver

import (
	"context"
	"io"
	"log/slog"
	"testing"

	proto "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hetznercloud/csi-driver/internal/mock"
	"github.com/hetznercloud/csi-driver/internal/volumes"
)

var _ proto.NodeServer = (*NodeService)(nil)

type nodeServiceTestEnv struct {
	ctx                 context.Context
	service             *NodeService
	volumeMountService  *mock.VolumeMountService
	volumeResizeService *mock.VolumeResizeService
}

func newNodeServerTestEnv(t *testing.T) nodeServiceTestEnv {
	var (
		volumeMountService  = &mock.VolumeMountService{}
		volumeResizeService = &mock.VolumeResizeService{}
		volumeStatsService  = &mock.VolumeStatsService{}
	)
	return nodeServiceTestEnv{
		ctx: t.Context(),
		service: NewNodeService(
			slog.New(slog.DiscardHandler),
			"1",
			"loc",
			false,
			volumeMountService,
			volumeResizeService,
			volumeStatsService,
		),
		volumeMountService:  volumeMountService,
		volumeResizeService: volumeResizeService,
	}
}

func TestNodeServiceNodePublishVolume(t *testing.T) {
	env := newNodeServerTestEnv(t)

	env.volumeMountService.PublishFunc = func(_ context.Context, targetPath string, devicePath string, volumeID string, opts volumes.MountOpts) error {
		if targetPath != "target" {
			t.Errorf("unexpected target path passed to volume service: %s", targetPath)
		}
		if devicePath != "devpath" {
			t.Errorf("unexpected device path passed to volume mount service: %s", devicePath)
		}
		if volumeID != "1" {
			t.Errorf("unexpected volume id passed to volume mount service: %s", volumeID)
		}
		return nil
	}

	_, err := env.service.NodePublishVolume(env.ctx, &proto.NodePublishVolumeRequest{
		VolumeId:   "1",
		TargetPath: "target",
		VolumeCapability: &proto.VolumeCapability{
			AccessMode: &proto.VolumeCapability_AccessMode{
				Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
			},
			AccessType: &proto.VolumeCapability_Mount{
				Mount: &proto.VolumeCapability_MountVolume{
					FsType:     "ext4",
					MountFlags: []string{"flag1", "flag2"},
				},
			},
		},
		PublishContext: map[string]string{
			"devicePath": "devpath",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNodeServiceNodePublishBlockVolume(t *testing.T) {
	env := newNodeServerTestEnv(t)

	env.volumeMountService.PublishFunc = func(
		_ context.Context, targetPath, devicePath, volumeID string, opts volumes.MountOpts,
	) error {
		if targetPath != "target" {
			t.Errorf("unexpected target path: %s", targetPath)
		}
		if devicePath != "devpath" {
			t.Errorf("unexpected device path: %s", devicePath)
		}
		if volumeID != "1" {
			t.Errorf("unexpected volume id: %s", volumeID)
		}
		return nil
	}

	_, err := env.service.NodePublishVolume(env.ctx, &proto.NodePublishVolumeRequest{
		VolumeId:   "1",
		TargetPath: "target",
		VolumeCapability: &proto.VolumeCapability{
			AccessMode: &proto.VolumeCapability_AccessMode{
				Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
			},
			AccessType: &proto.VolumeCapability_Block{
				Block: &proto.VolumeCapability_BlockVolume{},
			},
		},
		PublishContext: map[string]string{"devicePath": "devpath"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNodeServiceNodePublishEncryptionOpenOpts(t *testing.T) {
	testCases := []struct {
		Name    string
		Secrets map[string]string
		Want    volumes.LUKSOpenOpts
		Code    codes.Code
	}{
		{
			Name:    "defaults",
			Secrets: map[string]string{"encryption-passphrase": "secret"},
			Want:    volumes.LUKSOpenOpts{},
		},
		{
			Name: "read workqueue disabled",
			Secrets: map[string]string{
				"encryption-passphrase":             "secret",
				"encryption-disable-read-workqueue": "true",
			},
			Want: volumes.LUKSOpenOpts{DisableReadWorkqueue: true},
		},
		{
			Name: "write workqueue disabled",
			Secrets: map[string]string{
				"encryption-passphrase":              "secret",
				"encryption-disable-write-workqueue": "true",
			},
			Want: volumes.LUKSOpenOpts{DisableWriteWorkqueue: true},
		},
		{
			Name: "both workqueues explicitly enabled",
			Secrets: map[string]string{
				"encryption-passphrase":              "secret",
				"encryption-disable-read-workqueue":  "false",
				"encryption-disable-write-workqueue": "false",
			},
			Want: volumes.LUKSOpenOpts{},
		},
		{
			Name: "invalid value",
			Secrets: map[string]string{
				"encryption-passphrase":             "secret",
				"encryption-disable-read-workqueue": "yes",
			},
			Code: codes.InvalidArgument,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.Name, func(t *testing.T) {
			env := newNodeServerTestEnv(t)

			env.volumeMountService.PublishFunc = func(
				_ context.Context,
				_ string,
				_ string,
				_ string,
				opts volumes.MountOpts,
			) error {
				if opts.EncryptionOpenOpts != testCase.Want {
					t.Errorf("unexpected encryption open opts: %+v, want %+v", opts.EncryptionOpenOpts, testCase.Want)
				}
				return nil
			}

			_, err := env.service.NodePublishVolume(env.ctx, &proto.NodePublishVolumeRequest{
				VolumeId:   "1",
				TargetPath: "target",
				VolumeCapability: &proto.VolumeCapability{
					AccessMode: &proto.VolumeCapability_AccessMode{
						Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
					},
					AccessType: &proto.VolumeCapability_Mount{
						Mount: &proto.VolumeCapability_MountVolume{FsType: "ext4"},
					},
				},
				PublishContext: map[string]string{"devicePath": "devpath"},
				Secrets:        testCase.Secrets,
			})
			if status.Code(err) != testCase.Code {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNodeServiceNodePublishEncryptionFormatOpts(t *testing.T) {
	testCases := []struct {
		Name    string
		Secrets map[string]string
		Want    volumes.LUKSFormatOpts
		Code    codes.Code
	}{
		{
			Name:    "defaults",
			Secrets: map[string]string{"encryption-passphrase": "secret"},
			Want:    volumes.LUKSFormatOpts{},
		},
		{
			Name: "luks1",
			Secrets: map[string]string{
				"encryption-passphrase":   "secret",
				"encryption-luks-version": "luks1",
			},
			Want: volumes.LUKSFormatOpts{Version: volumes.LUKSVersion1},
		},
		{
			Name: "luks2",
			Secrets: map[string]string{
				"encryption-passphrase":   "secret",
				"encryption-luks-version": "luks2",
			},
			Want: volumes.LUKSFormatOpts{Version: volumes.LUKSVersion2},
		},
		{
			Name: "invalid value",
			Secrets: map[string]string{
				"encryption-passphrase":   "secret",
				"encryption-luks-version": "LUKS2",
			},
			Code: codes.InvalidArgument,
		},
		{
			Name: "empty value",
			Secrets: map[string]string{
				"encryption-passphrase":   "secret",
				"encryption-luks-version": "",
			},
			Code: codes.InvalidArgument,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.Name, func(t *testing.T) {
			env := newNodeServerTestEnv(t)

			env.volumeMountService.PublishFunc = func(
				_ context.Context,
				_ string,
				_ string,
				_ string,
				opts volumes.MountOpts,
			) error {
				if opts.EncryptionFormatOpts != testCase.Want {
					t.Errorf("unexpected encryption format opts: %+v, want %+v", opts.EncryptionFormatOpts, testCase.Want)
				}
				return nil
			}

			_, err := env.service.NodePublishVolume(env.ctx, &proto.NodePublishVolumeRequest{
				VolumeId:   "1",
				TargetPath: "target",
				VolumeCapability: &proto.VolumeCapability{
					AccessMode: &proto.VolumeCapability_AccessMode{
						Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
					},
					AccessType: &proto.VolumeCapability_Mount{
						Mount: &proto.VolumeCapability_MountVolume{FsType: "ext4"},
					},
				},
				PublishContext: map[string]string{"devicePath": "devpath"},
				Secrets:        testCase.Secrets,
			})
			if status.Code(err) != testCase.Code {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNodeServiceNodePublishPublishError(t *testing.T) {
	env := newNodeServerTestEnv(t)

	env.volumeMountService.PublishFunc = func(_ context.Context, targetPath string, devicePath string, volumeID string, opts volumes.MountOpts) error {
		return io.EOF
	}

	_, err := env.service.NodePublishVolume(env.ctx, &proto.NodePublishVolumeRequest{
		VolumeId:   "1",
		TargetPath: "target",
		VolumeCapability: &proto.VolumeCapability{
			AccessMode: &proto.VolumeCapability_AccessMode{
				Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
			},
			AccessType: &proto.VolumeCapability_Mount{
				Mount: &proto.VolumeCapability_MountVolume{
					FsType:     "ext4",
					MountFlags: []string{"flag1", "flag2"},
				},
			},
		},
		PublishContext: map[string]string{
			"devicePath": "devpath",
		},
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNodeServiceNodePublishVolumeInputErrors(t *testing.T) {
	env := newNodeServerTestEnv(t)

	testCases := []struct {
		Name string
		Req  *proto.NodePublishVolumeRequest
		Code codes.Code
	}{
		{
			Name: "empty volume id",
			Req: &proto.NodePublishVolumeRequest{
				TargetPath: "target",
				VolumeCapability: &proto.VolumeCapability{
					AccessMode: &proto.VolumeCapability_AccessMode{
						Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
					},
					AccessType: &proto.VolumeCapability_Mount{
						Mount: &proto.VolumeCapability_MountVolume{
							FsType:     "ext4",
							MountFlags: []string{"flag1", "flag2"},
						},
					},
				},
			},
			Code: codes.InvalidArgument,
		},
		{
			Name: "empty target path",
			Req: &proto.NodePublishVolumeRequest{
				VolumeId: "1",
				VolumeCapability: &proto.VolumeCapability{
					AccessMode: &proto.VolumeCapability_AccessMode{
						Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
					},
					AccessType: &proto.VolumeCapability_Mount{
						Mount: &proto.VolumeCapability_MountVolume{
							FsType:     "ext4",
							MountFlags: []string{"flag1", "flag2"},
						},
					},
				},
			},
			Code: codes.InvalidArgument,
		},
		{
			Name: "no mount access type",
			Req: &proto.NodePublishVolumeRequest{
				VolumeId:   "1",
				TargetPath: "target",
				VolumeCapability: &proto.VolumeCapability{
					AccessMode: &proto.VolumeCapability_AccessMode{
						Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
					},
				},
			},
			Code: codes.InvalidArgument,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.Name, func(t *testing.T) {
			_, err := env.service.NodePublishVolume(env.ctx, testCase.Req)
			if status.Code(err) != testCase.Code {
				t.Fatalf("unexpected error: %s", err)
			}
		})
	}
}

func TestNodeServiceNodeUnpublishVolume(t *testing.T) {
	env := newNodeServerTestEnv(t)

	env.volumeMountService.UnpublishFunc = func(_ context.Context, targetPath string) error {
		if targetPath != "target" {
			t.Errorf("unexpected target path passed to volume service: %s", targetPath)
		}
		return nil
	}

	_, err := env.service.NodeUnpublishVolume(env.ctx, &proto.NodeUnpublishVolumeRequest{
		VolumeId:   "1",
		TargetPath: "target",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNodeServiceNodeUnpublishUnpublishError(t *testing.T) {
	env := newNodeServerTestEnv(t)

	env.volumeMountService.UnpublishFunc = func(_ context.Context, targetPath string) error {
		return io.EOF
	}

	_, err := env.service.NodeUnpublishVolume(env.ctx, &proto.NodeUnpublishVolumeRequest{
		VolumeId:   "1",
		TargetPath: "target",
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNodeServiceNodeUnpublishVolumeInputErrors(t *testing.T) {
	env := newNodeServerTestEnv(t)

	testCases := []struct {
		Name string
		Req  *proto.NodeUnpublishVolumeRequest
		Code codes.Code
	}{
		{
			Name: "empty volume id",
			Req: &proto.NodeUnpublishVolumeRequest{
				TargetPath: "target",
			},
			Code: codes.InvalidArgument,
		},
		{
			Name: "empty target path",
			Req: &proto.NodeUnpublishVolumeRequest{
				VolumeId: "1",
			},
			Code: codes.InvalidArgument,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.Name, func(t *testing.T) {
			_, err := env.service.NodeUnpublishVolume(env.ctx, testCase.Req)
			if status.Code(err) != testCase.Code {
				t.Fatalf("unexpected error: %s", err)
			}
		})
	}
}

func TestNodeServiceNodeGetCapabilities(t *testing.T) {
	env := newNodeServerTestEnv(t)

	req := &proto.NodeGetCapabilitiesRequest{}
	resp, err := env.service.NodeGetCapabilities(env.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if c := len(resp.GetCapabilities()); c != 2 {
		t.Fatalf("unexpected number of capabilities: %d", c)
	}

	caprpc := resp.GetCapabilities()[0].GetRpc()
	if caprpc == nil {
		t.Fatal("unexpected capability at index 0")
	}
	if caprpc.GetType() != proto.NodeServiceCapability_RPC_EXPAND_VOLUME {
		t.Errorf("unexpected type: %s", caprpc.GetType())
	}

	caprpc = resp.GetCapabilities()[1].GetRpc()
	if caprpc == nil {
		t.Fatal("unexpected capability at index 1")
	}
	if caprpc.GetType() != proto.NodeServiceCapability_RPC_GET_VOLUME_STATS {
		t.Errorf("unexpected type: %s", caprpc.GetType())
	}
}

func TestNodeServiceNodeGetInfo(t *testing.T) {
	env := newNodeServerTestEnv(t)

	req := &proto.NodeGetInfoRequest{}
	resp, err := env.service.NodeGetInfo(env.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetNodeId() != "1" {
		t.Errorf("unexpected node id: %s", resp.GetNodeId())
	}
	if resp.GetMaxVolumesPerNode() != MaxVolumesPerNode {
		t.Errorf("unexpected max volumes per node: %d", resp.GetMaxVolumesPerNode())
	}
}

func TestNodeServiceNodeExpandVolume(t *testing.T) {
	env := newNodeServerTestEnv(t)

	env.volumeMountService.PathExistsFunc = func(path string) (bool, error) {
		if path != "volumePath" {
			t.Errorf("unexpected volume path passed to volume mount service: %s", path)
		}
		return true, nil
	}
	env.volumeResizeService.ResizeFunc = func(_ context.Context, volumePath string, volumeID string) error {
		if volumePath != "volumePath" {
			t.Errorf("unexpected volume path passed to volume service: %s", volumePath)
		}
		if volumeID != "1" {
			t.Errorf("unexpected volume id passed to volume service: %s", volumeID)
		}
		return nil
	}

	_, err := env.service.NodeExpandVolume(env.ctx, &proto.NodeExpandVolumeRequest{
		VolumeId:   "1",
		VolumePath: "volumePath",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNodeServiceNodeExpandBlockVolume(t *testing.T) {
	env := newNodeServerTestEnv(t)

	env.volumeMountService.PathExistsFunc = func(path string) (bool, error) {
		if path != "volumePath" {
			t.Errorf("unexpected volume path passed to volume mount service: %s", path)
		}
		return true, nil
	}
	env.volumeResizeService.ResizeFunc = func(_ context.Context, volumePath string, volumeID string) error {
		t.Errorf("This function should never be called.")
		return nil
	}

	_, err := env.service.NodeExpandVolume(env.ctx, &proto.NodeExpandVolumeRequest{
		VolumeId:   "1",
		VolumePath: "volumePath",
		VolumeCapability: &proto.VolumeCapability{
			AccessMode: &proto.VolumeCapability_AccessMode{
				Mode: proto.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
			},
			AccessType: &proto.VolumeCapability_Block{Block: &proto.VolumeCapability_BlockVolume{}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNodeServiceNodeExpandVolumeInputErrors(t *testing.T) {
	env := newNodeServerTestEnv(t)

	testCases := []struct {
		Name string
		Req  *proto.NodeExpandVolumeRequest
		Code codes.Code
	}{
		{
			Name: "empty volume path",
			Req: &proto.NodeExpandVolumeRequest{
				VolumeId: "1",
			},
			Code: codes.InvalidArgument,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.Name, func(t *testing.T) {
			_, err := env.service.NodeExpandVolume(env.ctx, testCase.Req)
			if status.Code(err) != testCase.Code {
				t.Fatalf("unexpected error: %s", err)
			}
		})
	}
}
