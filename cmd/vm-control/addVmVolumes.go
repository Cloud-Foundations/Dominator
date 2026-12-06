package main

import (
	"fmt"
	"net"

	hyperclient "github.com/Cloud-Foundations/Dominator/hypervisor/client"
	"github.com/Cloud-Foundations/Dominator/lib/log"
	"github.com/Cloud-Foundations/Dominator/lib/types"
	proto "github.com/Cloud-Foundations/Dominator/proto/hypervisor"
)

func addVmVolumesSubcommand(args []string, logger log.DebugLogger) error {
	if err := addVmVolumes(args[0], logger); err != nil {
		return fmt.Errorf("error adding VM volumes: %s", err)
	}
	return nil
}

func addVmVolumes(vmHostname string, logger log.DebugLogger) error {
	if vmIP, hypervisor, err := lookupVmAndHypervisor(vmHostname); err != nil {
		return err
	} else {
		return addVmVolumesOnHypervisor(hypervisor, vmIP, logger)
	}
}

func addVmVolumesOnHypervisor(hypervisor string, ipAddr net.IP,
	logger log.DebugLogger) error {
	client, err := dialHypervisor(hypervisor)
	if err != nil {
		return err
	}
	defer client.Close()
	if len(volumeInterfaces) < 1 &&
		len(volumeTypes) < 1 {
		sizes := make([]uint64, 0, len(secondaryVolumeSizes))
		for _, size := range secondaryVolumeSizes {
			sizes = append(sizes, uint64(size))
		}
		return hyperclient.AddVmVolumes(client, ipAddr, sizes)
	}
	var volumes []proto.Volume
	for index, size := range secondaryVolumeSizes {
		volume := proto.Volume{Size: uint64(size)}
		if index < len(volumeInterfaces) {
			volume.Interface = volumeInterfaces[index]
		}
		if index < len(volumeTypes) {
			volume.Type = volumeTypes[index]
		}
		if volume.Interface == proto.VolumeInterfaceDFM {
			volume.DFM.NvramSize = types.Bytes(size) >> 6
			volume.DFM.Profile = "hopper_qlc_difdix"
		}
		volumes = append(volumes, volume)
	}
	return hyperclient.AddVmVolumesFull(client, ipAddr, volumes)
}
