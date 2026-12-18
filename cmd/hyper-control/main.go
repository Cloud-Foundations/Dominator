package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/Cloud-Foundations/Dominator/lib/constants"
	"github.com/Cloud-Foundations/Dominator/lib/flags/commands"
	"github.com/Cloud-Foundations/Dominator/lib/flags/loadflags"
	"github.com/Cloud-Foundations/Dominator/lib/flagutil"
	"github.com/Cloud-Foundations/Dominator/lib/log"
	"github.com/Cloud-Foundations/Dominator/lib/log/cmdlogger"
	"github.com/Cloud-Foundations/Dominator/lib/net/rrdialer"
	"github.com/Cloud-Foundations/Dominator/lib/srpc"
	"github.com/Cloud-Foundations/Dominator/lib/srpc/setupclient"
	"github.com/Cloud-Foundations/Dominator/lib/tags"
	proto "github.com/Cloud-Foundations/Dominator/proto/hypervisor"
)

var (
	connectTimeout = flag.Duration("connectTimeout", 15*time.Second,
		"connection timeout")
	doNotRelease = flag.Bool("doNotRelease", false,
		"If true, do not release image after rollout")
	externalLeaseHostnames flagutil.StringList
	externalLeaseAddresses proto.AddressList
	emailBodyFilename      = flag.String("emailBodyFilename", "",
		"Filename containing body of email message to send (default is to read from stdin")
	emailDomain = flag.String("emailDomain", "",
		"Email domain to sent notifications to")
	emailSubject = flag.String("emailSubject", "Hypervisor %s maintenance",
		"Subject line contents. The Hypervisor name is inserted")
	encrypt = flag.Bool("encrypt", true,
		"If true, encrypt file-systems when installing OS")
	fleetManagerHostname = flag.String("fleetManagerHostname", "",
		"Hostname of Fleet Manager")
	fleetManagerPortNum = flag.Uint("fleetManagerPortNum",
		constants.FleetManagerPortNumber,
		"Port number of Fleet Resource Manager")
	forceImageChange = flag.Bool("forceImageChange", false,
		"If true, force an upgrade even if changing the image stream. USE WITH CAUTION")
	hypervisorHostname = flag.String("hypervisorHostname", "",
		"Hostname of hypervisor")
	hypervisorPortNum = flag.Uint("hypervisorPortNum",
		constants.HypervisorPortNumber, "Port number of hypervisor")
	hypervisorTags         tags.Tags
	ignoreMissingLocalTags = flag.Bool("ignoreMissingLocalTags", false,
		"If true, ignore missing local tags when connecting to Fleet Manager")
	imageServerHostname = flag.String("imageServerHostname", "localhost",
		"Hostname of image server")
	imageServerPortNum = flag.Uint("imageServerPortNum",
		constants.ImageServerPortNumber,
		"Port number of image server")
	installerImageStream = flag.String("installerImageStream", "",
		"Name of default image stream for building bootable installer ISO")
	installerPortNum = flag.Uint("installerPortNum",
		constants.InstallerPortNumber, "Port number of installer")
	location = flag.String("location", "",
		"Location to search for hypervisors")
	lockTimeout = flag.Duration("lockTimeout", 15*time.Second,
		"Time to hold the lock")
	offerTimeout = flag.Duration("offerTimeout", time.Minute+time.Second,
		"How long to offer DHCP OFFERs and ACKs")
	maxConcurrent = flag.Uint("maxConcurrent", 0,
		"Maximum number of concurrent updates for rollout-image (default infinite)")
	maxUpdates = flag.Uint64("maxUpdates", 0,
		"Maximum number of updates to receive (default infinite)")
	memory              = flagutil.Size(4 << 30)
	netbootFiles        tags.Tags
	netbootFilesTimeout = flag.Duration("netbootFilesTimeout",
		time.Minute+time.Second,
		"How long to provide files via TFTP after last DHCP ACK")
	netbootTimeout = flag.Duration("netbootTimeout", time.Minute,
		"Time to wait for DHCP ACKs to be sent")
	networkInterfacesFile = flag.String("networkInterfacesFile", "",
		"File containing network interfaces for show-network-configuration")
	numAcknowledgementsToWaitFor = flag.Uint("numAcknowledgementsToWaitFor",
		2, "Number of DHCP ACKs to wait for")
	postTagCommand = flag.String("postTagCommand", "",
		"Optional command to run after tagging update for Hypervisor. The Hypervisor name is given as the argument")
	postUpdateCommand = flag.String("postUpdateCommand", "",
		"Optional command to run after reboot update of Hypervisor. The Hypervisor name is given as the argument")
	preUpdateCommand = flag.String("preUpdateCommand", "",
		"Optional command to run before reboot update of Hypervisor. The Hypervisor name is given as the argument")
	randomSeedBytes = flag.Uint("randomSeedBytes", 0,
		"Number of bytes of random seed data to inject into installing machine")
	smtpServer            = flag.String("smtpServer", "", "Address of SMTP server")
	storageLayoutFilename = flag.String("storageLayoutFilename", "",
		"Name of file containing storage layout for installing machine")
	subnetIDs       flagutil.StringList
	targetImageName = flag.String("targetImageName", "",
		"Name of image to install for netboot-{host,vm}")
	topologyDir = flag.String("topologyDir", "",
		"Name of local topology directory in Git repository")
	tryFastUpdate = flag.Bool("tryFastUpdate", false,
		"If true, try to determine the controlling Dominator and perform a FastUpdate")
	updateTimeout = flag.Duration("updateTimeout", 15*time.Minute,
		"Time to wait for a Hypervisor to complete update")
	useKexec = flag.Bool("useKexec", false,
		"If true, use kexec to reboot into newly installed OS")
	vncViewer   = flag.String("vncViewer", "", "Path to VNC viewer for VM")
	volumeSizes = flagutil.SizeList{16 << 30}
	writeLock   = flag.Bool("writeLock", false, "If true, hold a write lock")

	rrDialer *rrdialer.Dialer
)

func init() {
	flag.Var(&externalLeaseAddresses, "externalLeaseAddresses",
		"List of addresses for register-external-leases")
	flag.Var(&externalLeaseHostnames, "externalLeaseHostnames",
		"Optional list of hostnames for register-external-leases")
	flag.Var(&hypervisorTags, "hypervisorTags", "Tags to apply to Hypervisor")
	flag.Var(&memory, "memory", "memory for VM")
	flag.Var(&netbootFiles, "netbootFiles", "Extra files served by TFTP server")
	flag.Var(&subnetIDs, "subnetIDs", "Subnet IDs for VM")
	flag.Var(&volumeSizes, "volumeSizes", "Sizes for volumes for VM")
}

func printUsage() {
	w := flag.CommandLine.Output()
	fmt.Fprintln(w, "Usage: hyper-control [flags...] command [args...]")
	fmt.Fprintln(w, "Common flags:")
	flag.PrintDefaults()
	fmt.Fprintln(w, "Commands:")
	commands.PrintCommandsAligned(w, subcommands)
}

var subcommands = []commands.Command{
	{"add-address", "MACaddr [IPaddr]", 1, 2, addAddressSubcommand},
	{"add-subnet", "ID IPgateway IPmask DNSserver...", 4, -1,
		addSubnetSubcommand},
	{"change-tags", "", 0, 0, changeTagsSubcommand},
	{"connect-to-vm-manager", "IPaddr", 1, 1, connectToVmManagerSubcommand},
	{"disable-hypervisor", "", 0, 0, disableHypervisorSubcommand},
	{"enable-hypervisor", "", 0, 0, enableHypervisorSubcommand},
	{"get-capacity", "", 0, 0, getCapacitySubcommand},
	{"get-identity-provider", "", 0, 0, getIdentityProviderSubcommand},
	{"get-machine-info", "hostname", 1, 1, getMachineInfoSubcommand},
	{"get-public-key", "", 0, 0, getPublicKeySubcommand},
	{"get-updates", "", 0, 0, getUpdatesSubcommand},
	{"hold-lock", "", 0, 0, holdLockSubcommand},
	{"hold-vm-lock", "", 1, 1, holdVmLockSubcommand},
	{"installer-shell", "hostname", 1, 1, installerShellSubcommand},
	{"list-volume-directories", "", 0, 0, listVolumeDirectoriesSubcommand},
	{"make-installer-iso", "hostname dirname", 2, 2,
		makeInstallerIsoSubcommand},
	{"move-ip-address", "IPaddr", 1, 1, moveIpAddressSubcommand},
	{"netboot-host", "hostname", 1, 1, netbootHostSubcommand},
	{"netboot-machine", "MACaddr IPaddr [hostname]", 2, 3,
		netbootMachineSubcommand},
	{"netboot-vm", "", 0, 0, netbootVmSubcommand},
	{"power-off", "", 0, 0, powerOffSubcommand},
	{"power-on", "", 0, 0, powerOnSubcommand},
	{"register-external-leases", "", 0, 0, registerExternalLeasesSubcommand},
	{"reinstall", "", 0, 0, reinstallSubcommand},
	{"remove-excess-addresses", "MaxFreeAddr", 1, 1,
		removeExcessAddressesSubcommand},
	{"remove-ip-address", "IPaddr", 1, 1, removeIpAddressSubcommand},
	{"remove-mac-address", "MACaddr", 1, 1, removeMacAddressSubcommand},
	{"rollout-image", "name", 1, 1, rolloutImageSubcommand},
	{"send-email-to-hypervisor-vm-owners", "", 0, 0,
		sendEmailToHypervisorVmOwnersSubcommand},
	{"show-network-configuration", "", 0, 0,
		showNetworkConfigurationSubcommand},
	{"update-network-configuration", "", 0, 0,
		updateNetworkConfigurationSubcommand},
	{"watch-dhcp", "[interface]", 0, 1, watchDhcpSubcommand},
	{"write-netboot-files", "hostname dirname", 2, 2,
		writeNetbootFilesSubcommand},
}

func loadCerts(logger log.DebugLogger) error {
	err := setupclient.SetupTlsWithParams(setupclient.Params{Logger: logger})
	if err == nil {
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if os.Geteuid() != 0 {
		return err
	}
	cert, e := tls.LoadX509KeyPair("/etc/ssl/hypervisor/cert.pem",
		"/etc/ssl/hypervisor/key.pem")
	if e != nil {
		return err
	}
	srpc.RegisterClientTlsConfig(&tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
		Certificates:       []tls.Certificate{cert},
	})
	return nil
}

func doMain() int {
	if err := loadflags.LoadForCli("hyper-control"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	flag.Usage = printUsage
	flag.Parse()
	if flag.NArg() < 1 {
		printUsage()
		return 2
	}
	logger := cmdlogger.New()
	srpc.SetDefaultLogger(logger)
	if err := loadCerts(logger); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var err error
	rrDialer, err = rrdialer.New(&net.Dialer{Timeout: time.Second * 10}, "",
		logger)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer rrDialer.WaitForBackgroundResults(time.Second)
	return commands.RunCommands(subcommands, printUsage, logger)
}

func main() {
	os.Exit(doMain())
}
