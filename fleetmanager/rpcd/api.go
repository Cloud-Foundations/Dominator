package rpcd

import (
	"fmt"
	"io"

	"github.com/Cloud-Foundations/Dominator/fleetmanager/allocator"
	"github.com/Cloud-Foundations/Dominator/fleetmanager/hypervisors"
	"github.com/Cloud-Foundations/Dominator/lib/log"
	"github.com/Cloud-Foundations/Dominator/lib/srpc"
	"github.com/Cloud-Foundations/Dominator/lib/srpc/serverutil"
)

type Config struct {
	PerUserConcurrentCallLimits map[string]uint // Overrides the defaults.
}

type Params struct {
	AllocationManager  *allocator.Manager
	HypervisorsManager *hypervisors.Manager
	Logger             log.DebugLogger
}

type srpcType struct {
	allocationManager  *allocator.Manager
	hypervisorsManager *hypervisors.Manager
	logger             log.DebugLogger
	*serverutil.PerUserMethodLimiter
}

type htmlWriter srpcType

func (hw *htmlWriter) WriteHtml(writer io.Writer) {
	hw.writeHtml(writer)
}

func Setup(config Config, params Params) (
	*htmlWriter, error) {
	perUserMethodLimits := map[string]uint{
		"GetMachineInfo": 1,
		"GetUpdates":     1,
	}
	for method, limit := range config.PerUserConcurrentCallLimits {
		if _, ok := perUserMethodLimits[method]; !ok {
			return nil, fmt.Errorf("cannot set per-user limit for method: %s",
				method)
		}
		perUserMethodLimits[method] = limit
	}
	srpcObj := &srpcType{
		allocationManager:  params.AllocationManager,
		hypervisorsManager: params.HypervisorsManager,
		logger:             params.Logger,
		PerUserMethodLimiter: serverutil.NewPerUserMethodLimiter(
			perUserMethodLimits),
	}
	srpc.RegisterNameWithOptions("FleetManager", srpcObj,
		srpc.ReceiverOptions{
			PublicMethods: []string{
				"Allocate",
				"CancelAllocation",
				"ChangeMachineTags",
				"GetAllocationUpdates",
				"GetHypervisorForVM",
				"GetHypervisorsInLocation",
				"GetIpInfo",
				"GetMachineInfo",
				"GetUpdates",
				"ListHypervisorLocations",
				"ListHypervisorsInLocation",
				"ListVMsInLocation",
				"PowerOnMachine",
			}})
	return (*htmlWriter)(srpcObj), nil
}
