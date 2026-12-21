package driver

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"

	proto "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hetznercloud/csi-driver/internal/volumes"
)

type NodeService struct {
	proto.UnimplementedNodeServer

	logger                   *slog.Logger
	serverID                 string
	serverLocation           string
	enableProvidedByTopology bool
	volumeMountService       volumes.MountService
	volumeResizeService      volumes.ResizeService
	volumeStatsService       volumes.StatsService
}

func NewNodeService(
	logger *slog.Logger,
	serverID string,
	serverLocation string,
	enableProvidedByTopology bool,
	volumeMountService volumes.MountService,
	volumeResizeService volumes.ResizeService,
	volumeStatsService volumes.StatsService,
) *NodeService {
	return &NodeService{
		logger:                   logger,
		serverID:                 serverID,
		serverLocation:           serverLocation,
		enableProvidedByTopology: enableProvidedByTopology,
		volumeMountService:       volumeMountService,
		volumeResizeService:      volumeResizeService,
		volumeStatsService:       volumeStatsService,
	}
}

const (
	encryptionPassphraseKey            = "encryption-passphrase"
	encryptionLUKSVersionKey           = "encryption-luks-version"
	encryptionDisableReadWorkqueueKey  = "encryption-disable-read-workqueue"
	encryptionDisableWriteWorkqueueKey = "encryption-disable-write-workqueue"
)

func parseEncryptionFormatOpts(secrets map[string]string) (volumes.LUKSFormatOpts, error) {
	value, ok := secrets[encryptionLUKSVersionKey]
	if !ok {
		return volumes.LUKSFormatOpts{}, nil
	}
	switch version := volumes.LUKSVersion(value); version {
	case volumes.LUKSVersion1, volumes.LUKSVersion2:
		return volumes.LUKSFormatOpts{Version: version}, nil
	default:
		return volumes.LUKSFormatOpts{}, fmt.Errorf(
			"invalid value %q for secret key %s: must be %q or %q",
			value,
			encryptionLUKSVersionKey,
			volumes.LUKSVersion1,
			volumes.LUKSVersion2,
		)
	}
}

func parseEncryptionOpenOpts(secrets map[string]string) (volumes.LUKSOpenOpts, error) {
	var opts volumes.LUKSOpenOpts
	flags := []struct {
		key    string
		target *bool
	}{
		{encryptionDisableReadWorkqueueKey, &opts.DisableReadWorkqueue},
		{encryptionDisableWriteWorkqueueKey, &opts.DisableWriteWorkqueue},
	}
	for _, flag := range flags {
		value, ok := secrets[flag.key]
		if !ok {
			continue
		}
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return volumes.LUKSOpenOpts{}, fmt.Errorf("invalid value %q for secret key %s: must be a boolean", value, flag.key)
		}
		*flag.target = parsed
	}
	return opts, nil
}

func (s *NodeService) NodeStageVolume(_ context.Context, _ *proto.NodeStageVolumeRequest) (*proto.NodeStageVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "not supported")
}

func (s *NodeService) NodeUnstageVolume(_ context.Context, _ *proto.NodeUnstageVolumeRequest) (*proto.NodeUnstageVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "not supported")
}

func (s *NodeService) NodePublishVolume(ctx context.Context, req *proto.NodePublishVolumeRequest) (*proto.NodePublishVolumeResponse, error) {
	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing volume id")
	}
	if req.GetTargetPath() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing target path")
	}

	devicePath := req.GetPublishContext()["devicePath"]
	if devicePath == "" {
		return nil, status.Error(codes.InvalidArgument, "missing device path")
	}

	encryptionFormatOpts, err := parseEncryptionFormatOpts(req.GetSecrets())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	encryptionOpenOpts, err := parseEncryptionOpenOpts(req.GetSecrets())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	var opts volumes.MountOpts
	switch {
	case req.GetVolumeCapability().GetBlock() != nil:
		opts = volumes.MountOpts{
			BlockVolume:          true,
			EncryptionPassphrase: req.GetSecrets()[encryptionPassphraseKey],
			EncryptionFormatOpts: encryptionFormatOpts,
			EncryptionOpenOpts:   encryptionOpenOpts,
		}
	case req.GetVolumeCapability().GetMount() != nil:
		mount := req.GetVolumeCapability().GetMount()
		opts = volumes.MountOpts{
			FSType:               mount.GetFsType(),
			Readonly:             req.GetReadonly(),
			Additional:           mount.GetMountFlags(),
			EncryptionPassphrase: req.GetSecrets()[encryptionPassphraseKey],
			EncryptionFormatOpts: encryptionFormatOpts,
			EncryptionOpenOpts:   encryptionOpenOpts,
			FsFormatOptions:      req.GetVolumeContext()["fsFormatOptions"],
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "publish volume: unsupported volume capability")
	}

	if err := s.volumeMountService.Publish(ctx, req.GetTargetPath(), devicePath, req.GetVolumeId(), opts); err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("failed to publish volume: %s", err))
	}
	return &proto.NodePublishVolumeResponse{}, nil
}

func (s *NodeService) NodeUnpublishVolume(ctx context.Context, req *proto.NodeUnpublishVolumeRequest) (*proto.NodeUnpublishVolumeResponse, error) {
	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing volume id")
	}
	if req.GetTargetPath() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing target path")
	}

	if err := s.volumeMountService.Unpublish(ctx, req.GetTargetPath()); err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("failed to unpublish volume: %s", err))
	}

	resp := &proto.NodeUnpublishVolumeResponse{}
	return resp, nil
}

func (s *NodeService) NodeGetVolumeStats(_ context.Context, req *proto.NodeGetVolumeStatsRequest) (*proto.NodeGetVolumeStatsResponse, error) {
	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing volume id")
	}
	if req.GetVolumePath() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing volume path")
	}

	volumeExists, err := s.volumeMountService.PathExists(req.GetVolumePath())
	if err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("failed to check for volume existence: %s", err))
	}
	if !volumeExists {
		return nil, status.Error(codes.NotFound, fmt.Sprintf("volume %s is not available on this node", req.GetVolumePath()))
	}

	totalBytes, availableBytes, usedBytes, err := s.volumeStatsService.ByteFilesystemStats(req.GetVolumePath())
	if err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("failed to get volume byte stats: %s", err))
	}

	totalINodes, usedINodes, freeINodes, err := s.volumeStatsService.INodeFilesystemStats(req.GetVolumePath())
	if err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("failed to get volume inode stats: %s", err))
	}

	return &proto.NodeGetVolumeStatsResponse{
		Usage: []*proto.VolumeUsage{
			{
				Unit:      proto.VolumeUsage_BYTES,
				Available: availableBytes,
				Total:     totalBytes,
				Used:      usedBytes,
			},
			{
				Unit:      proto.VolumeUsage_INODES,
				Available: freeINodes,
				Total:     totalINodes,
				Used:      usedINodes,
			},
		},
	}, nil
}

func (s *NodeService) NodeGetCapabilities(_ context.Context, _ *proto.NodeGetCapabilitiesRequest) (*proto.NodeGetCapabilitiesResponse, error) {
	return &proto.NodeGetCapabilitiesResponse{
		Capabilities: []*proto.NodeServiceCapability{
			{
				Type: &proto.NodeServiceCapability_Rpc{
					Rpc: &proto.NodeServiceCapability_RPC{
						Type: proto.NodeServiceCapability_RPC_EXPAND_VOLUME,
					},
				},
			},
			{
				Type: &proto.NodeServiceCapability_Rpc{
					Rpc: &proto.NodeServiceCapability_RPC{
						Type: proto.NodeServiceCapability_RPC_GET_VOLUME_STATS,
					},
				},
			},
		},
	}, nil
}

func (s *NodeService) NodeGetInfo(_ context.Context, _ *proto.NodeGetInfoRequest) (*proto.NodeGetInfoResponse, error) {
	resp := &proto.NodeGetInfoResponse{
		NodeId:            s.serverID,
		MaxVolumesPerNode: MaxVolumesPerNode,
		AccessibleTopology: &proto.Topology{
			Segments: map[string]string{
				TopologySegmentLocation: s.serverLocation,
			},
		},
	}

	if s.enableProvidedByTopology {
		resp.AccessibleTopology.Segments[ProvidedByLabel] = "cloud"
	}

	return resp, nil
}

func (s *NodeService) NodeExpandVolume(ctx context.Context, req *proto.NodeExpandVolumeRequest) (*proto.NodeExpandVolumeResponse, error) {
	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing volume id")
	}
	if req.GetVolumePath() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing volume path")
	}
	volumeExists, err := s.volumeMountService.PathExists(req.GetVolumePath())
	if err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("failed to check for volume existence: %s", err))
	}

	if !volumeExists {
		return nil, status.Error(codes.NotFound, fmt.Sprintf("volume %s is not available on this node", req.GetVolumePath()))
	}

	if req.GetVolumeCapability().GetBlock() == nil {
		if err := s.volumeResizeService.Resize(ctx, req.GetVolumePath(), req.GetVolumeId()); err != nil {
			return nil, status.Error(codes.Internal, fmt.Sprintf("failed to resize volume: %s", err))
		}
	}

	return &proto.NodeExpandVolumeResponse{}, nil
}
