package rpcd

import (
	"github.com/Cloud-Foundations/Dominator/lib/errors"
	"github.com/Cloud-Foundations/Dominator/lib/srpc"
	"github.com/Cloud-Foundations/Dominator/proto/hypervisor"
)

func (t *srpcType) AddVmVolumes(conn *srpc.Conn,
	request hypervisor.AddVmVolumesRequest,
	reply *hypervisor.AddVmVolumesResponse) error {
	var err error
	if len(request.Volumes) > 0 {
		err = t.manager.AddVmVolumesFull(request.IpAddress,
			conn.GetAuthInformation(), request.Volumes)
	} else {
		err = t.manager.AddVmVolumes(request.IpAddress,
			conn.GetAuthInformation(), request.VolumeSizes)
	}
	*reply = hypervisor.AddVmVolumesResponse{errors.ErrorToString(err)}
	return nil
}
