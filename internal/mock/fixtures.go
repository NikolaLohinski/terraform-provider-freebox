package mock

import (
	"strings"
	"time"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

// SeedAPIVersion replaces the APIVersion metadata returned by APIVersion.
func (c *Client) SeedAPIVersion(v types.APIVersion) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.apiVersion = v
}

// SeedPermissions replaces the Permissions returned by Login.
func (c *Client) SeedPermissions(p types.Permissions) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.permissions = p
}

// SeedSystemInfo replaces the SystemConfig returned by GetSystemInfo.
func (c *Client) SeedSystemInfo(info types.SystemConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.systemInfo = info
}

// SeedLanConfig replaces the LanConfig returned by GetLanConfig.
func (c *Client) SeedLanConfig(cfg types.LanConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.lanConfig = cfg
}

// SeedLanInterface registers or replaces a LAN interface and its hosts.
func (c *Client) SeedLanInterface(name string, hosts ...types.LanInterfaceHost) {
	c.mu.Lock()
	defer c.mu.Unlock()

	m := make(map[string]types.LanInterfaceHost, len(hosts))
	for _, h := range hosts {
		cloned := cloneLanHost(h)
		if cloned.Interface == "" {
			cloned.Interface = name
		}
		m[cloned.ID] = cloned
	}
	c.lanInterfaces[name] = m
}

// SeedDirectory creates a directory and any missing parent directories in the
// in-memory filesystem, returning an error if any ancestor or target entry
// conflicts with a regular file.
func (c *Client) SeedDirectory(dirPath string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalizeFSKey(dirPath)
	if err := c.validateParentDirsLocked(key); err != nil {
		return err
	}
	if existing, exists := c.fsEntries[key]; exists && !existing.isDir {
		return client.ErrDestinationConflict
	}
	if err := c.ensureParentDirsLocked(key); err != nil {
		return err
	}
	c.fsEntries[key] = &fsEntry{
		isDir:   true,
		modTime: uint64(time.Now().Unix()),
	}
	return nil
}

// SeedFile creates or overwrites a file (and any missing parent directories) in
// the in-memory filesystem, returning an error if any parent ancestor is a
// regular file.
func (c *Client) SeedFile(filePath string, content []byte, contentType string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalizeFSKey(filePath)
	return c.writeFileLocked(key, content, contentType)
}

// SeedVirtualDisk registers a virtual disk entry and ensures a backing file
// exists at diskPath in the in-memory filesystem, returning an error if any
// parent ancestor is a regular file or if diskPath is an existing directory.
func (c *Client) SeedVirtualDisk(diskPath string, info types.VirtualDiskInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalizeFSKey(diskPath)
	if existing, exists := c.fsEntries[key]; exists {
		if existing.isDir {
			return client.ErrDestinationConflict
		}
	} else {
		if err := c.writeFileLocked(key, []byte("mock-virtual-disk"), "application/octet-stream"); err != nil {
			return err
		}
	}
	c.virtualDisks[key] = info
	return nil
}

// SeedVirtualDiskTask inserts or replaces a VirtualMachineDiskTask fixture and
// advances the internal disk task ID counter past task.ID.
func (c *Client) SeedVirtualDiskTask(task types.VirtualMachineDiskTask) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if task.ID > c.nextDiskTaskID {
		c.nextDiskTaskID = task.ID
	}
	c.virtualDiskTasks[task.ID] = task
}

func cloneHashes(hashes map[types.HashType]string) map[types.HashType]string {
	if len(hashes) == 0 {
		return nil
	}
	out := make(map[types.HashType]string, len(hashes))
	for k, v := range hashes {
		norm := strings.ToLower(strings.TrimSpace(v))
		if norm != "" {
			out[k] = norm
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SeedFileHashes attaches precomputed cryptographic digest overrides to an
// existing non-directory file in the in-memory filesystem. Overrides are
// preserved across copies/moves and cleared when the file content is
// overwritten.
func (c *Client) SeedFileHashes(filePath string, hashes map[types.HashType]string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalizeFSKey(filePath)
	entry, ok := c.fsEntries[key]
	if !ok || entry.isDir {
		return
	}
	entry.hashes = cloneHashes(hashes)
}

// SeedDownloadURL registers deterministic payload bytes returned when
// AddDownloadTask downloads rawURL.
func (c *Client) SeedDownloadURL(rawURL string, content []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()

	buf := make([]byte, len(content))
	copy(buf, content)
	c.downloadURLData[rawURL] = buf
	delete(c.downloadURLHashes, rawURL)
}

// SeedDownloadURLWithHashes registers deterministic payload bytes along with
// precomputed digest overrides for AddDownloadTask verification and subsequent
// AddHashFileTask calls on the downloaded file.
func (c *Client) SeedDownloadURLWithHashes(rawURL string, content []byte, hashes map[types.HashType]string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	buf := make([]byte, len(content))
	copy(buf, content)
	c.downloadURLData[rawURL] = buf
	if cloned := cloneHashes(hashes); len(cloned) > 0 {
		c.downloadURLHashes[rawURL] = cloned
	} else {
		delete(c.downloadURLHashes, rawURL)
	}
}

// SeedDownloadConfiguration replaces the stored DownloadConfiguration.
func (c *Client) SeedDownloadConfiguration(cfg types.DownloadConfiguration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.downloadConfig = cloneDownloadConfig(cfg)
}

// SeedVirtualMachineInfo replaces the base VirtualMachinesInfo host capacities.
func (c *Client) SeedVirtualMachineInfo(info types.VirtualMachinesInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.vmInfo = cloneVMInfo(info)
}

// SeedVirtualMachineDistributions replaces the list of VM distributions
// returned by GetVirtualMachineDistributions.
func (c *Client) SeedVirtualMachineDistributions(dists []types.VirtualMachineDistribution) {
	c.mu.Lock()
	defer c.mu.Unlock()

	out := make([]types.VirtualMachineDistribution, len(dists))
	copy(out, dists)
	c.vmDistributions = out
}

// SeedVirtualMachine inserts or replaces a virtual machine fixture and advances
// the internal VM ID counter past vm.ID.
func (c *Client) SeedVirtualMachine(vm types.VirtualMachine) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if vm.ID > c.nextVMID {
		c.nextVMID = vm.ID
	}
	c.vms[vm.ID] = cloneVM(vm)
}

// SeedPortForwardingRule inserts or replaces a port forwarding rule fixture and
// advances the internal rule ID counter past rule.ID.
func (c *Client) SeedPortForwardingRule(rule types.PortForwardingRule) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if rule.ID > c.nextPortForwardID {
		c.nextPortForwardID = rule.ID
	}
	c.portForwardRules[rule.ID] = clonePortForwardRule(rule)
}

// SeedDHCPStaticLease inserts or replaces a DHCP static lease fixture, keyed by
// uppercase normalized MAC/ID.
func (c *Client) SeedDHCPStaticLease(lease types.DHCPStaticLeaseInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()

	key := strings.ToUpper(lease.ID)
	if key == "" {
		key = strings.ToUpper(lease.Mac)
	}
	cloned := cloneDHCPLease(lease)
	cloned.ID = key
	if cloned.Mac == "" {
		cloned.Mac = key
	} else {
		cloned.Mac = strings.ToUpper(cloned.Mac)
	}
	c.dhcpLeases[key] = cloned
}

// SeedVPNServerConfig inserts or replaces a VPN server slot configuration.
func (c *Client) SeedVPNServerConfig(id types.VPNServerID, cfg types.VPNServerConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()

	cloned := cloneVPNServerConfig(cfg)
	if cloned.ID == "" {
		cloned.ID = id
	}
	c.vpnServers[id] = cloned
}

// SeedVPNUser inserts or replaces a VPN user fixture.
func (c *Client) SeedVPNUser(payload types.VPNUserPayload) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.vpnUsers[payload.Login] = vpnUserEntry{
		login:       payload.Login,
		password:    payload.Password,
		description: payload.Description,
	}
}

// SeedSambaConfiguration replaces the stored SambaConfiguration.
func (c *Client) SeedSambaConfiguration(cfg types.SambaConfiguration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sambaConfig = cfg
}

// SeedAFPConfiguration replaces the stored AFPConfiguration.
func (c *Client) SeedAFPConfiguration(cfg types.AFPConfiguration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.afpConfig = cfg
}

// SeedProfile inserts or replaces a Profile fixture.
func (c *Client) SeedProfile(profile types.Profile) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.profiles[profile.ID] = profile
}

// SeedNetworkControl inserts or replaces a NetworkControlInfo fixture.
func (c *Client) SeedNetworkControl(info types.NetworkControlInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.networkControls[info.ProfileID] = cloneNetworkControl(info)
}
