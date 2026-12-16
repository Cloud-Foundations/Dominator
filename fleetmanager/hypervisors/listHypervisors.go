package hypervisors

import (
	"bufio"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/Cloud-Foundations/Dominator/lib/constants"
	"github.com/Cloud-Foundations/Dominator/lib/format"
	"github.com/Cloud-Foundations/Dominator/lib/html"
	"github.com/Cloud-Foundations/Dominator/lib/json"
	"github.com/Cloud-Foundations/Dominator/lib/tags"
	"github.com/Cloud-Foundations/Dominator/lib/tags/tagmatcher"
	"github.com/Cloud-Foundations/Dominator/lib/url"
	fm_proto "github.com/Cloud-Foundations/Dominator/proto/fleetmanager"
	hyper_proto "github.com/Cloud-Foundations/Dominator/proto/hypervisor"
)

const (
	showOK = iota
	showOKorDisabled
	showConnected
	showDisabled
	showAll
	showOff
)

type hypervisorList []*hypervisorType

func getMiltiplier(low, high uint64) (uint, string) {
	shift, miltiplier := format.GetMiltiplier(high)
	if low == 0 || low>>shift > 0 {
		return shift, miltiplier
	}
	return format.GetMiltiplier(low)
}

func makeUrlQueryTagmatcher(
	queryValues map[string][]string) *tagmatcher.TagMatcher {
	if len(queryValues) < 1 {
		return nil
	}
	tagsToMatch := make(map[string][]string)
	for _, queryTag := range queryValues["tag"] {
		split := strings.Split(queryTag, "=")
		if len(split) != 2 {
			continue
		}
		key := split[0]
		value := split[1]
		tagsToMatch[key] = append(tagsToMatch[key], value)
	}
	return tagmatcher.New(tagsToMatch, false)
}

func roundUpMemoryInMiB(input uint64) uint64 {
	numShift := 0
	memoryInMiB := input
	for ; memoryInMiB >= 16; numShift++ {
		memoryInMiB >>= 1
	}
	if memoryInMiB == 15 {
		memoryInMiB++
		memoryInMiB <<= numShift
	} else {
		memoryInMiB = input
	}
	return memoryInMiB
}

func writeHypervisorTotalsStats(hypervisors []*hypervisorType, location string,
	numVMs uint, tw *html.TableWriter) {
	var memoryInMiBAllocated, memoryInMiBTotal uint64
	var milliCPUsAllocated uint64
	var cpusTotal uint
	var volumeBytesAllocated, volumeBytesTotal uint64
	for _, h := range hypervisors {
		memoryInMiBAllocated += h.AllocatedMemory
		memoryInMiBTotal += roundUpMemoryInMiB(h.MemoryInMiB)
		milliCPUsAllocated += h.AllocatedMilliCPUs
		cpusTotal += h.NumCPUs
		volumeBytesAllocated += h.AllocatedVolumeBytes
		volumeBytesTotal += h.TotalVolumeBytes
	}
	memoryShift, memoryMultiplier := format.GetMiltiplier(
		memoryInMiBAllocated << 20)
	if memoryInMiBAllocated == 0 {
		memoryShift, memoryMultiplier = format.GetMiltiplier(
			memoryInMiBTotal << 20)
	}
	volumeShift, volumeMultiplier := format.GetMiltiplier(
		volumeBytesAllocated)
	if volumeBytesAllocated == 0 {
		volumeShift, volumeMultiplier = format.GetMiltiplier(
			volumeBytesTotal)
	}
	var vmsString string
	if location == "" {
		vmsString = fmt.Sprintf("<a href=\"listVMs\">%d</a>", numVMs)
	} else {
		vmsString = fmt.Sprintf("<a href=\"listVMs?location=%s\">%d</a>",
			location, numVMs)
	}
	tw.WriteRow("", "",
		"<b>TOTAL</b>",
		"",
		"",
		"",
		"",
		"",
		"",
		fmt.Sprintf("%s/%d", format.FormatMilli(milliCPUsAllocated), cpusTotal),
		fmt.Sprintf("%d/%d %sB",
			memoryInMiBAllocated<<20>>memoryShift,
			memoryInMiBTotal<<20>>memoryShift,
			memoryMultiplier),
		fmt.Sprintf("%d/%d %sB",
			volumeBytesAllocated>>volumeShift,
			volumeBytesTotal>>volumeShift,
			volumeMultiplier),
		vmsString)
	tw.WriteRow("", "",
		"<b>USAGE</b>",
		"",
		"",
		"",
		"",
		"",
		"",
		fmt.Sprintf("%d%%",
			safeDivide(milliCPUsAllocated, uint64(cpusTotal))/10),
		fmt.Sprintf("%d%%",
			safeDivide(memoryInMiBAllocated*100, memoryInMiBTotal)),
		fmt.Sprintf("%d%%",
			safeDivide(volumeBytesAllocated*100, volumeBytesTotal)),
		"")
}

func (h *hypervisorType) getHealthStatus(url bool) string {
	healthStatus := h.ProbeStatus.String()
	if h.ProbeStatus == fm_proto.ProbeStatusConnected {
		if h.healthStatus != "" {
			healthStatus = h.healthStatus
		} else if h.Disabled {
			healthStatus = "disabled"
		}
	}
	if url {
		return fmt.Sprintf("<a href=\"http://%s:%d/\">%s</a>",
			h.Hostname, constants.HypervisorPortNumber, healthStatus)
	}
	return healthStatus
}

func (h *hypervisorType) getNumVMs() uint {
	h.mutex.RLock()
	defer h.mutex.RUnlock()
	return uint(len(h.vms))
}

func (h *hypervisorType) writeStats(tw *html.TableWriter) uint {
	machine := &h.Machine
	var architectureType string
	if machine.ArchitectureType != hyper_proto.ArchitectureTypeAuto {
		architectureType = machine.ArchitectureType.String()
	}
	machineType := machine.Tags["Type"]
	if machineTypeURL := machine.Tags["TypeURL"]; machineTypeURL != "" {
		machineType = `<a href="` + machineTypeURL + `">` + machineType +
			`</a>`
	}
	memoryInMiB := roundUpMemoryInMiB(h.MemoryInMiB)
	memoryShift, memoryMultiplier := getMiltiplier(h.AllocatedMemory<<20,
		memoryInMiB<<20)
	volumeShift, volumeMultiplier := getMiltiplier(
		h.AllocatedVolumeBytes, h.TotalVolumeBytes)
	numVMs := h.getNumVMs()
	var serialNumber string
	if h.IPMI.Hostname == "" {
		serialNumber = h.serialNumber
	} else if h.serialNumber == "" {
		serialNumber = fmt.Sprintf(
			"<a href=\"https://%s/\">&nbsp;&nbsp;&nbsp;&nbsp;</a>",
			h.IPMI.Hostname)
	} else {
		serialNumber = fmt.Sprintf("<a href=\"https://%s/\">%s</a>",
			h.IPMI.Hostname, h.serialNumber)
	}
	tw.WriteRow("", "",
		fmt.Sprintf("<a href=\"showHypervisor?%s\">%s</a>",
			machine.Hostname, machine.Hostname),
		h.getHealthStatus(true),
		machine.HostIpAddress.String(),
		serialNumber,
		fmt.Sprintf("<a href=\"listHypervisors?location=%s\">%s</a>",
			h.location, h.location),
		architectureType,
		machineType,
		fmt.Sprintf("%s/%d",
			format.FormatMilli(h.AllocatedMilliCPUs), h.NumCPUs),
		fmt.Sprintf("%d/%d %sB",
			h.AllocatedMemory<<20>>memoryShift,
			memoryInMiB<<20>>memoryShift,
			memoryMultiplier),
		fmt.Sprintf("%d/%d %sB",
			h.AllocatedVolumeBytes>>volumeShift,
			h.TotalVolumeBytes>>volumeShift,
			volumeMultiplier),
		fmt.Sprintf("<a href=\"http://%s:%d/listVMs\">%d</a>",
			machine.Hostname, constants.HypervisorPortNumber,
			numVMs),
	)
	return numVMs
}

func (m *Manager) listHypervisors(topologyDir string, showFilter int,
	subnetId string, architectureType hyper_proto.ArchitectureType,
	tagsToMatch *tagmatcher.TagMatcher) (hypervisorList, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	machines, err := m.topology.ListMachines(topologyDir)
	if err != nil {
		return nil, err
	}
	hypervisors := make([]*hypervisorType, 0, len(machines))
	for _, machine := range machines {
		if subnetId != "" {
			hasSubnet, _ := m.topology.CheckIfMachineHasSubnet(
				machine.Hostname, subnetId)
			if !hasSubnet {
				continue
			}
		}
		hypervisor := m.hypervisors[machine.Hostname]
		if architectureType != hyper_proto.ArchitectureTypeAuto &&
			architectureType != hypervisor.ArchitectureType {
			continue
		}
		if tagsToMatch != nil {
			if !tagsToMatch.MatchEach(machine.Tags) &&
				!tagsToMatch.MatchEach(hypervisor.localTags) {
				continue
			}
		}
		switch showFilter {
		case showOK:
			if hypervisor.ProbeStatus == fm_proto.ProbeStatusConnected &&
				!hypervisor.Disabled &&
				(hypervisor.healthStatus == "" ||
					hypervisor.healthStatus == "healthy") {
				hypervisors = append(hypervisors, hypervisor)
			}
		case showOKorDisabled:
			if hypervisor.ProbeStatus == fm_proto.ProbeStatusConnected &&
				(hypervisor.healthStatus == "" ||
					hypervisor.healthStatus == "healthy") {
				hypervisors = append(hypervisors, hypervisor)
			}
		case showConnected:
			if hypervisor.ProbeStatus == fm_proto.ProbeStatusConnected {
				hypervisors = append(hypervisors, hypervisor)
			}
		case showDisabled:
			if hypervisor.ProbeStatus == fm_proto.ProbeStatusConnected &&
				hypervisor.Disabled {
				hypervisors = append(hypervisors, hypervisor)
			}
		case showAll:
			hypervisors = append(hypervisors, hypervisor)
		case showOff:
			if hypervisor.ProbeStatus == fm_proto.ProbeStatusOff {
				hypervisors = append(hypervisors, hypervisor)
			}
		}
	}
	return hypervisors, nil
}

func (m *Manager) listHypervisorsHandler(w http.ResponseWriter,
	req *http.Request) {
	parsedQuery := url.ParseQuery(req.URL)
	architecture := parsedQuery.Table["architecture"]
	var architectureType hyper_proto.ArchitectureType
	if architecture != "" {
		if err := architectureType.Set(architecture); err != nil {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, "%s: %s\n", architecture, err)
			return
		}
	}
	tagMatcher := makeUrlQueryTagmatcher(req.URL.Query())
	writer := bufio.NewWriter(w)
	defer writer.Flush()
	_, err := m.getTopology()
	if err != nil {
		fmt.Fprintln(writer, err)
		return
	}
	showFilter := showAll
	switch parsedQuery.Table["state"] {
	case "connected":
		showFilter = showConnected
	case "disabled":
		showFilter = showDisabled
	case "OK":
		showFilter = showOK
	case "off":
		showFilter = showOff
	}
	locationFilter := parsedQuery.Table["location"]
	hypervisors, err := m.listHypervisors(locationFilter, showFilter, "",
		architectureType, tagMatcher)
	if err != nil {
		fmt.Fprintln(writer, err)
		return
	}
	sort.Sort(hypervisors)
	if parsedQuery.OutputType() == url.OutputTypeText {
		for _, hypervisor := range hypervisors {
			fmt.Fprintln(writer, hypervisor.Machine.Hostname)
		}
		return
	}
	if parsedQuery.OutputType() == url.OutputTypeJson {
		json.WriteWithIndent(writer, "    ", hypervisors)
		return
	}
	fmt.Fprintf(writer, "<title>List of hypervisors</title>\n")
	writer.WriteString(commonStyleSheet)
	fmt.Fprintln(writer, "<body>")
	fmt.Fprintln(writer, `<table border="1" style="width:100%">`)
	tw, _ := html.NewTableWriter(writer, true,
		"Name", "Status", "IP Addr", "Serial Number", "Location",
		"Architecture", "Type", "CPUs", "RAM", "Storage", "NumVMs")
	var numVMs uint
	for _, hypervisor := range hypervisors {
		numVMs += hypervisor.writeStats(tw)
	}
	writeHypervisorTotalsStats(hypervisors, locationFilter, numVMs, tw)
	tw.Close()
	fmt.Fprintln(writer, "</body>")
}

func (m *Manager) listHypervisorsInLocation(
	request fm_proto.ListHypervisorsInLocationRequest) (
	fm_proto.ListHypervisorsInLocationResponse, error) {
	showFilter := showOK
	if request.IncludeUnhealthy {
		showFilter = showConnected
	} else if request.IncludeDisabled {
		showFilter = showOKorDisabled
	}
	hypervisors, err := m.listHypervisors(request.Location, showFilter,
		request.SubnetId, request.ArchitectureType,
		tagmatcher.New(request.HypervisorTagsToMatch, false))
	if err != nil {
		return fm_proto.ListHypervisorsInLocationResponse{}, err
	}
	addresses := make([]string, 0, len(hypervisors))
	var tagsForHypervisors []tags.Tags
	for _, hypervisor := range hypervisors {
		addresses = append(addresses,
			fmt.Sprintf("%s:%d",
				hypervisor.Machine.Hostname, constants.HypervisorPortNumber))
		if len(request.TagsToInclude) > 0 {
			hypervisorTags := make(tags.Tags)
			for _, key := range request.TagsToInclude {
				if value, ok := hypervisor.Machine.Tags[key]; ok {
					hypervisorTags[key] = value
				}
				if value, ok := hypervisor.localTags[key]; ok {
					hypervisorTags[key] = value
				}
			}
			tagsForHypervisors = append(tagsForHypervisors, hypervisorTags)
		}
	}
	return fm_proto.ListHypervisorsInLocationResponse{
		HypervisorAddresses: addresses,
		TagsForHypervisors:  tagsForHypervisors,
	}, nil
}

func (list hypervisorList) Len() int {
	return len(list)
}

func (list hypervisorList) Less(i, j int) bool {
	if list[i].location < list[j].location {
		return true
	} else if list[i].location > list[j].location {
		return false
	} else {
		return list[i].Machine.Hostname < list[j].Machine.Hostname
	}
}

func (list hypervisorList) Swap(i, j int) {
	list[i], list[j] = list[j], list[i]
}
