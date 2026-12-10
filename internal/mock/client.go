// Package mock provides a thread-safe, stateful in-memory implementation of
// github.com/nikolalohinski/free-go/client.Client for testing without real
// Freebox hardware.
package mock

import (
	"context"
	"sync"
	"time"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

// Compile-time interface check against free-go/client.Client.
var _ client.Client = (*Client)(nil)

// ErrorHook intercepts mock API calls and may return an error to inject
// failures for a given client method name.
type ErrorHook func(ctx context.Context, method string) error

// Client is a stateful, thread-safe in-memory Freebox API client mock.
type Client struct {
	mu sync.RWMutex

	// Auth and client configuration.
	appID        string
	privateToken types.PrivateToken
	httpClient   client.HTTPClient
	loggedIn     bool
	apiVersion   types.APIVersion
	permissions  types.Permissions
	systemInfo   types.SystemConfig

	// Error-injection hooks.
	errorHook        ErrorHook
	methodErrors     map[string]error
	methodErrorsOnce map[string]error

	// Event bus subscribers.
	nextSubID   int64
	subscribers map[int64]*eventSubscriber

	// Monotonic ID counters.
	nextPortForwardID int64
	nextVMID          int64
	nextDiskTaskID    int64
	nextFSTaskID      int64
	nextDownloadID    int64
	nextUploadID      int64

	// Network, LAN, DHCP, and port forwarding state.
	lanConfig        types.LanConfig
	lanInterfaces    map[string]map[string]types.LanInterfaceHost
	dhcpLeases       map[string]types.DHCPStaticLeaseInfo
	portForwardRules map[int64]types.PortForwardingRule

	// Virtual machines and virtual disks state.
	vmInfo           types.VirtualMachinesInfo
	vmDistributions  []types.VirtualMachineDistribution
	vms              map[int64]types.VirtualMachine
	virtualDisks     map[string]types.VirtualDiskInfo
	virtualDiskTasks map[int64]types.VirtualMachineDiskTask

	// Filesystem, hashing, downloads, and uploads state.
	fsEntries         map[string]*fsEntry
	fsTasks           map[int64]types.FileSystemTask
	hashResults       map[int64]string
	downloadConfig    types.DownloadConfiguration
	downloadTasks     map[int64]*downloadEntry
	downloadURLData   map[string][]byte
	downloadURLHashes map[string]map[types.HashType]string
	uploadTasks       map[int64]*uploadEntry

	// VPN state.
	vpnServers map[types.VPNServerID]types.VPNServerConfig
	vpnUsers   map[string]vpnUserEntry

	// Netshare state.
	sambaConfig types.SambaConfiguration
	afpConfig   types.AFPConfiguration

	// Network control and profiles state.
	profiles        map[types.ProfileID]types.Profile
	networkControls map[types.ProfileID]types.NetworkControlInfo
}

// New creates a new stateful in-memory mock Freebox client initialized with
// realistic default Freebox state.
func New() *Client {
	now := uint64(time.Now().Unix())

	c := &Client{
		apiVersion: types.APIVersion{
			UID:            "mock-freebox-uid",
			DeviceName:     "Freebox Server",
			DeviceType:     "FreeboxServer8,1",
			APIVersion:     "10.0",
			APIDomain:      "mock.fbxos.fr",
			APIBaseURL:     "/api/",
			BoxModelName:   "Freebox Server (r1)",
			BoxModel:       "fbxgw8r",
			HTTPSPort:      443,
			HTTPSAvailable: true,
		},
		permissions: types.Permissions{
			Parental:   true,
			Player:     true,
			Explorer:   true,
			TV:         true,
			Wdo:        true,
			Downloader: true,
			Profile:    true,
			Camera:     true,
			Settings:   true,
			Calls:      true,
			Home:       true,
			PVR:        true,
			VM:         true,
			Contacts:   true,
		},
		systemInfo: types.SystemConfig{
			FirmwareVersion:  "4.8.15",
			Mac:              "AA:BB:CC:DD:EE:FF",
			Serial:           "MOCK-SERIAL-0001",
			Uptime:           "1 jour 2 heures",
			UptimeVal:        93600,
			BoardName:        "fbxgw8r",
			TempCPUM:         52,
			TempSW:           45,
			TempCPUB:         50,
			FanRPM:           1400,
			BoxAuthenticated: true,
			DiskStatus:       types.DiskStatusActive,
			BoxFlavor:        types.BoxFlavorFull,
			UserMainStorage:  "Freebox",
		},
		methodErrors:     make(map[string]error),
		methodErrorsOnce: make(map[string]error),
		subscribers:      make(map[int64]*eventSubscriber),
		lanConfig: types.LanConfig{
			IP:          "192.168.1.254",
			Name:        "Freebox Server",
			NameDNS:     "freebox-server",
			NameMDNS:    "Freebox-Server",
			NameNetBIOS: "Freebox",
			Mode:        types.LanModeRouter,
		},
		lanInterfaces: map[string]map[string]types.LanInterfaceHost{
			"pub": {},
		},
		dhcpLeases:       make(map[string]types.DHCPStaticLeaseInfo),
		portForwardRules: make(map[int64]types.PortForwardingRule),
		vmInfo: types.VirtualMachinesInfo{
			SATAPorts:   []string{"sata-0"},
			USBPorts:    []string{"usb-external-type-a"},
			TotalMemory: 4096,
			TotalCPUs:   4,
		},
		vmDistributions: []types.VirtualMachineDistribution{
			{
				Hash: "sha256:0000000000000000000000000000000000000000000000000000000000000001",
				OS:   types.DebianOS,
				URL:  "https://cdimage.debian.org/images/cloud/bookworm/latest/debian-12-generic-arm64.qcow2",
				Name: "Debian 12",
			},
			{
				Hash: "sha256:0000000000000000000000000000000000000000000000000000000000000002",
				OS:   types.UbuntuOS,
				URL:  "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-arm64.img",
				Name: "Ubuntu 24.04",
			},
		},
		vms:              make(map[int64]types.VirtualMachine),
		virtualDisks:     make(map[string]types.VirtualDiskInfo),
		virtualDiskTasks: make(map[int64]types.VirtualMachineDiskTask),
		fsEntries: map[string]*fsEntry{
			"": {
				isDir:   true,
				modTime: now,
			},
			"Freebox": {
				isDir:   true,
				modTime: now,
			},
		},
		fsTasks:     make(map[int64]types.FileSystemTask),
		hashResults: make(map[int64]string),
		downloadConfig: types.DownloadConfiguration{
			MaxDownloadingTasks: 5,
			DownloadDir:         types.Base64Path("/Freebox/Téléchargements"),
			WatchDir:            types.Base64Path("/Freebox/Téléchargements"),
			Throttling: types.DlThrottlingConfig{
				Mode: types.DlThrottlingModeNormal,
			},
			Bt: types.DlBtConfig{
				MaxPeers:      100,
				CryptoSupport: types.DlBtCryptoSupportAllowed,
			},
		},
		downloadTasks:     make(map[int64]*downloadEntry),
		downloadURLData:   make(map[string][]byte),
		downloadURLHashes: make(map[string]map[types.HashType]string),
		uploadTasks:       make(map[int64]*uploadEntry),
		vpnServers: map[types.VPNServerID]types.VPNServerConfig{
			types.VPNServerIDPPTP: {
				ID:       types.VPNServerIDPPTP,
				Type:     types.VPNServerTypePPTP,
				Enabled:  false,
				Port:     1723,
				MinPort:  1,
				MaxPort:  65535,
				IPStart:  "192.168.27.64",
				IPEnd:    "192.168.27.94",
				IP6Start: "",
				IP6End:   "",
			},
			types.VPNServerIDOpenVPNRouted: {
				ID:         types.VPNServerIDOpenVPNRouted,
				Type:       types.VPNServerTypeOpenVPN,
				Enabled:    false,
				EnableIPv4: true,
				EnableIPv6: false,
				Port:       1194,
				MinPort:    1,
				MaxPort:    65535,
				ConfOpenVPN: &types.OpenVPNConfig{
					Cipher:          types.OpenVPNCipherAES256,
					DisableFragment: false,
					UseTCP:          false,
				},
				IPStart:  "192.168.27.1",
				IPEnd:    "192.168.27.30",
				IP6Start: "fd00:27::1",
				IP6End:   "fd00:27::ffff",
			},
			types.VPNServerIDOpenVPNBridge: {
				ID:      types.VPNServerIDOpenVPNBridge,
				Type:    types.VPNServerTypeOpenVPN,
				Enabled: false,
				Port:    1195,
				MinPort: 1,
				MaxPort: 65535,
				ConfOpenVPN: &types.OpenVPNConfig{
					Cipher:          types.OpenVPNCipherAES256,
					DisableFragment: false,
					UseTCP:          false,
				},
				IPStart:  "192.168.1.100",
				IPEnd:    "192.168.1.120",
				IP6Start: "",
				IP6End:   "",
			},
		},
		vpnUsers: make(map[string]vpnUserEntry),
		sambaConfig: types.SambaConfiguration{
			FileShareEnabled:  true,
			PrintShareEnabled: false,
			LogonEnabled:      false,
			LogonUser:         "freebox",
			Workgroup:         "WORKGROUP",
			V2Enabled:         true,
		},
		afpConfig: types.AFPConfiguration{
			Enabled:    false,
			GuestAllow: "no",
			ServerType: types.NetshareAFPServerTypeMacPro,
			LoginName:  "freebox",
		},
		profiles:        make(map[types.ProfileID]types.Profile),
		networkControls: make(map[types.ProfileID]types.NetworkControlInfo),
	}

	return c
}

// SetErrorHook registers a global error-injection hook invoked before every
// API method. Passing nil removes the hook.
func (c *Client) SetErrorHook(fn ErrorHook) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.errorHook = fn
}

// SetMethodError registers a persistent error returned on every call to the
// named client.Client method. Passing a nil error clears the entry.
func (c *Client) SetMethodError(method string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err == nil {
		delete(c.methodErrors, method)
		return
	}

	c.methodErrors[method] = err
}

// SetMethodErrorOnce registers a one-shot error returned on the next call to
// the named client.Client method and then automatically cleared. Passing a nil
// error clears any pending one-shot error for that method.
func (c *Client) SetMethodErrorOnce(method string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err == nil {
		delete(c.methodErrorsOnce, method)
		return
	}

	c.methodErrorsOnce[method] = err
}

// ClearErrors removes the global error hook and all persistent and one-shot
// method errors.
func (c *Client) ClearErrors() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.errorHook = nil
	c.methodErrors = make(map[string]error)
	c.methodErrorsOnce = make(map[string]error)
}

func (c *Client) checkError(ctx context.Context, method string) error {
	c.mu.RLock()
	hook := c.errorHook
	c.mu.RUnlock()

	if hook != nil {
		if err := hook(ctx, method); err != nil {
			return err
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if err, ok := c.methodErrorsOnce[method]; ok {
		delete(c.methodErrorsOnce, method)
		if err != nil {
			return err
		}
	}

	if err, ok := c.methodErrors[method]; ok && err != nil {
		return err
	}

	return nil
}

// WithAppID sets the application ID used by Authorize and Login.
func (c *Client) WithAppID(appID string) client.Client {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.appID = appID
	return c
}

// WithPrivateToken sets the private token used by Login.
func (c *Client) WithPrivateToken(token types.PrivateToken) client.Client {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.privateToken = token
	return c
}

// WithHTTPClient stores the configured HTTP client on the mock.
func (c *Client) WithHTTPClient(httpClient client.HTTPClient) client.Client {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.httpClient = httpClient
	return c
}

// APIVersion returns the seeded or default Freebox API version metadata.
func (c *Client) APIVersion(ctx context.Context) (types.APIVersion, error) {
	if err := c.checkError(ctx, "APIVersion"); err != nil {
		return types.APIVersion{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.apiVersion, nil
}

// Authorize validates that an app ID is configured and returns a private token.
func (c *Client) Authorize(ctx context.Context, _ types.AuthorizationRequest) (types.PrivateToken, error) {
	if err := c.checkError(ctx, "Authorize"); err != nil {
		return "", err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.appID == "" {
		return "", client.ErrAppIDIsNotSet
	}

	if c.privateToken == "" {
		c.privateToken = "mock-private-token-" + c.appID
	}

	return c.privateToken, nil
}

// Login validates that both app ID and private token are configured and returns
// the mock session permissions.
func (c *Client) Login(ctx context.Context) (types.Permissions, error) {
	if err := c.checkError(ctx, "Login"); err != nil {
		return types.Permissions{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.appID == "" {
		return types.Permissions{}, client.ErrAppIDIsNotSet
	}

	if c.privateToken == "" {
		return types.Permissions{}, client.ErrPrivateTokenIsNotSet
	}

	c.loggedIn = true
	return c.permissions, nil
}

// Logout clears the mock session login flag.
func (c *Client) Logout(ctx context.Context) error {
	if err := c.checkError(ctx, "Logout"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.loggedIn = false
	return nil
}

// GetSystemInfo returns the seeded or default Freebox system configuration.
func (c *Client) GetSystemInfo(ctx context.Context) (types.SystemConfig, error) {
	if err := c.checkError(ctx, "GetSystemInfo"); err != nil {
		return types.SystemConfig{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.systemInfo, nil
}
