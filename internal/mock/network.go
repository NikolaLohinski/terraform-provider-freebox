package mock

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

func dhcpStaticLeaseNotFoundErr() error {
	return fmt.Errorf("%w: %w", client.ErrDHCPStaticLeaseNotFound, &client.APIError{
		Code:    "noent",
		Message: "dhcp static lease not found",
	})
}

func cloneLanHost(host types.LanInterfaceHost) types.LanInterfaceHost {
	out := host
	if host.Names != nil {
		out.Names = make([]types.HostName, len(host.Names))
		copy(out.Names, host.Names)
	}
	if host.L3Connectivities != nil {
		out.L3Connectivities = make([]types.LanHostL3Connectivity, len(host.L3Connectivities))
		copy(out.L3Connectivities, host.L3Connectivities)
	}
	if host.NetworkControl != nil {
		nc := *host.NetworkControl
		out.NetworkControl = &nc
	}
	if host.AccessPoint != nil {
		ap := *host.AccessPoint
		if host.AccessPoint.WifiInformation != nil {
			wifi := *host.AccessPoint.WifiInformation
			ap.WifiInformation = &wifi
		}
		if host.AccessPoint.EthernetInformation != nil {
			eth := *host.AccessPoint.EthernetInformation
			ap.EthernetInformation = &eth
		}
		out.AccessPoint = &ap
	}
	return out
}

func clonePortForwardRule(rule types.PortForwardingRule) types.PortForwardingRule {
	out := rule
	if rule.Enabled != nil {
		val := *rule.Enabled
		out.Enabled = &val
	}
	if rule.Host != nil {
		h := cloneLanHost(*rule.Host)
		out.Host = &h
	}
	return out
}

func cloneDHCPLease(lease types.DHCPStaticLeaseInfo) types.DHCPStaticLeaseInfo {
	out := lease
	out.Host = cloneLanHost(lease.Host)
	return out
}

func (c *Client) findHostByIPLocked(ip string) *types.LanInterfaceHost {
	if ip == "" {
		return nil
	}

	ifaceNames := make([]string, 0, len(c.lanInterfaces))
	for name := range c.lanInterfaces {
		ifaceNames = append(ifaceNames, name)
	}
	sort.Strings(ifaceNames)

	for _, name := range ifaceNames {
		hosts := c.lanInterfaces[name]
		hostIDs := make([]string, 0, len(hosts))
		for id := range hosts {
			hostIDs = append(hostIDs, id)
		}
		sort.Strings(hostIDs)

		for _, id := range hostIDs {
			host := hosts[id]
			for _, l3 := range host.L3Connectivities {
				if l3.Address == ip {
					h := cloneLanHost(host)
					return &h
				}
			}
		}
	}

	return nil
}

func (c *Client) findHostByMACLocked(mac string) *types.LanInterfaceHost {
	upper := strings.ToUpper(mac)
	if upper == "" {
		return nil
	}

	ifaceNames := make([]string, 0, len(c.lanInterfaces))
	for name := range c.lanInterfaces {
		ifaceNames = append(ifaceNames, name)
	}
	sort.Strings(ifaceNames)

	for _, name := range ifaceNames {
		hosts := c.lanInterfaces[name]
		hostIDs := make([]string, 0, len(hosts))
		for id := range hosts {
			hostIDs = append(hostIDs, id)
		}
		sort.Strings(hostIDs)

		for _, id := range hostIDs {
			host := hosts[id]
			if strings.EqualFold(host.L2Ident.ID, upper) || strings.EqualFold(host.ID, upper) {
				h := cloneLanHost(host)
				return &h
			}
		}
	}

	return nil
}

func (c *Client) enrichPortForwardRuleLocked(rule *types.PortForwardingRule) {
	if rule.SourceIP == "" {
		rule.SourceIP = "0.0.0.0"
	}
	rule.Valid = true
	if host := c.findHostByIPLocked(rule.LanIP); host != nil {
		rule.Host = host
		rule.Hostname = host.PrimaryName
	} else {
		rule.Host = nil
		rule.Hostname = ""
	}
}

// ListPortForwardingRules returns all port forwarding rules sorted by ID.
func (c *Client) ListPortForwardingRules(ctx context.Context) ([]types.PortForwardingRule, error) {
	if err := c.checkError(ctx, "ListPortForwardingRules"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]int64, 0, len(c.portForwardRules))
	for id := range c.portForwardRules {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	result := make([]types.PortForwardingRule, 0, len(ids))
	for _, id := range ids {
		result = append(result, clonePortForwardRule(c.portForwardRules[id]))
	}

	return result, nil
}

// GetPortForwardingRule returns the port forwarding rule for identifier, or
// client.ErrPortForwardingRuleNotFound if it does not exist.
func (c *Client) GetPortForwardingRule(ctx context.Context, identifier int64) (types.PortForwardingRule, error) {
	if err := c.checkError(ctx, "GetPortForwardingRule"); err != nil {
		return types.PortForwardingRule{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	rule, ok := c.portForwardRules[identifier]
	if !ok {
		return types.PortForwardingRule{}, client.ErrPortForwardingRuleNotFound
	}

	return clonePortForwardRule(rule), nil
}

// CreatePortForwardingRule creates a new port forwarding rule with an
// auto-incremented ID and links it to any matching seeded LAN host.
func (c *Client) CreatePortForwardingRule(ctx context.Context, payload types.PortForwardingRulePayload) (types.PortForwardingRule, error) {
	if err := c.checkError(ctx, "CreatePortForwardingRule"); err != nil {
		return types.PortForwardingRule{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.nextPortForwardID++
	rule := types.PortForwardingRule{
		PortForwardingRulePayload: payload,
		ID:                        c.nextPortForwardID,
	}
	rule = clonePortForwardRule(rule)
	c.enrichPortForwardRuleLocked(&rule)
	c.portForwardRules[rule.ID] = rule

	return clonePortForwardRule(rule), nil
}

// UpdatePortForwardingRule updates an existing port forwarding rule, or returns
// client.ErrPortForwardingRuleNotFound if it does not exist.
func (c *Client) UpdatePortForwardingRule(ctx context.Context, identifier int64, payload types.PortForwardingRulePayload) (types.PortForwardingRule, error) {
	if err := c.checkError(ctx, "UpdatePortForwardingRule"); err != nil {
		return types.PortForwardingRule{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.portForwardRules[identifier]; !ok {
		return types.PortForwardingRule{}, client.ErrPortForwardingRuleNotFound
	}

	rule := types.PortForwardingRule{
		PortForwardingRulePayload: payload,
		ID:                        identifier,
	}
	rule = clonePortForwardRule(rule)
	c.enrichPortForwardRuleLocked(&rule)
	c.portForwardRules[identifier] = rule

	return clonePortForwardRule(rule), nil
}

// DeletePortForwardingRule deletes the port forwarding rule for identifier, or
// returns client.ErrPortForwardingRuleNotFound if it does not exist.
func (c *Client) DeletePortForwardingRule(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "DeletePortForwardingRule"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.portForwardRules[identifier]; !ok {
		return client.ErrPortForwardingRuleNotFound
	}

	delete(c.portForwardRules, identifier)
	return nil
}

// ListDHCPStaticLease returns all DHCP static leases sorted by ID.
func (c *Client) ListDHCPStaticLease(ctx context.Context) ([]types.DHCPStaticLeaseInfo, error) {
	if err := c.checkError(ctx, "ListDHCPStaticLease"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]string, 0, len(c.dhcpLeases))
	for id := range c.dhcpLeases {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	result := make([]types.DHCPStaticLeaseInfo, 0, len(ids))
	for _, id := range ids {
		result = append(result, cloneDHCPLease(c.dhcpLeases[id]))
	}

	return result, nil
}

// GetDHCPStaticLease returns the DHCP static lease for identifier
// (case-insensitive MAC). When missing, the returned error matches both
// client.ErrDHCPStaticLeaseNotFound and *client.APIError with Code == "noent".
func (c *Client) GetDHCPStaticLease(ctx context.Context, identifier string) (types.DHCPStaticLeaseInfo, error) {
	if err := c.checkError(ctx, "GetDHCPStaticLease"); err != nil {
		return types.DHCPStaticLeaseInfo{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	key := strings.ToUpper(identifier)
	lease, ok := c.dhcpLeases[key]
	if !ok {
		return types.DHCPStaticLeaseInfo{}, dhcpStaticLeaseNotFoundErr()
	}

	return cloneDHCPLease(lease), nil
}

// CreateDHCPStaticLease stores a new DHCP static lease keyed by uppercase MAC
// and returns a LanInterfaceHost whose ID matches the stored lease ID.
func (c *Client) CreateDHCPStaticLease(ctx context.Context, payload types.DHCPStaticLeasePayload) (types.LanInterfaceHost, error) {
	if err := c.checkError(ctx, "CreateDHCPStaticLease"); err != nil {
		return types.LanInterfaceHost{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	mac := strings.ToUpper(payload.Mac)
	if _, exists := c.dhcpLeases[mac]; exists {
		return types.LanInterfaceHost{}, &client.APIError{
			Code:    "exists",
			Message: "dhcp static lease already exists",
		}
	}

	hostname := payload.Hostname
	if hostname == "" {
		hostname = mac
	}

	host := types.LanInterfaceHost{
		ID:          mac,
		PrimaryName: hostname,
		Persistent:  true,
		Interface:   "pub",
		L2Ident: types.L2Ident{
			ID:   mac,
			Type: types.MacAddress,
		},
		L3Connectivities: []types.LanHostL3Connectivity{
			{
				Address:   payload.IP,
				Active:    true,
				Reachable: true,
				Type:      types.IPV4,
			},
		},
	}
	if existing := c.findHostByMACLocked(mac); existing != nil {
		host = *existing
		host.ID = mac
		if payload.Hostname != "" {
			host.PrimaryName = payload.Hostname
		}
	}

	lease := types.DHCPStaticLeaseInfo{
		ID:       mac,
		Mac:      mac,
		Comment:  payload.Comment,
		Hostname: hostname,
		IP:       payload.IP,
		Host:     cloneLanHost(host),
	}
	c.dhcpLeases[mac] = lease

	return cloneLanHost(host), nil
}

// UpdateDHCPStaticLease updates an existing DHCP static lease and returns the
// associated LanInterfaceHost whose ID matches the lease ID.
func (c *Client) UpdateDHCPStaticLease(ctx context.Context, identifier string, payload types.DHCPStaticLeasePayload) (types.LanInterfaceHost, error) {
	if err := c.checkError(ctx, "UpdateDHCPStaticLease"); err != nil {
		return types.LanInterfaceHost{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := strings.ToUpper(identifier)
	lease, ok := c.dhcpLeases[key]
	if !ok {
		return types.LanInterfaceHost{}, dhcpStaticLeaseNotFoundErr()
	}

	if payload.IP != "" {
		lease.IP = payload.IP
	}
	lease.Comment = payload.Comment
	if payload.Hostname != "" {
		lease.Hostname = payload.Hostname
		lease.Host.PrimaryName = payload.Hostname
	}
	if payload.IP != "" {
		updatedL3 := false
		for i := range lease.Host.L3Connectivities {
			if lease.Host.L3Connectivities[i].Type == types.IPV4 {
				lease.Host.L3Connectivities[i].Address = payload.IP
				updatedL3 = true
				break
			}
		}
		if !updatedL3 {
			lease.Host.L3Connectivities = append(lease.Host.L3Connectivities, types.LanHostL3Connectivity{
				Address:   payload.IP,
				Active:    true,
				Reachable: true,
				Type:      types.IPV4,
			})
		}
	}
	lease.Host.ID = lease.ID
	c.dhcpLeases[key] = lease

	return cloneLanHost(lease.Host), nil
}

// DeleteDHCPStaticLease removes a DHCP static lease by identifier
// (case-insensitive MAC), or returns a not-found error matching both
// client.ErrDHCPStaticLeaseNotFound and *client.APIError{Code: "noent"}.
func (c *Client) DeleteDHCPStaticLease(ctx context.Context, identifier string) error {
	if err := c.checkError(ctx, "DeleteDHCPStaticLease"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := strings.ToUpper(identifier)
	if _, ok := c.dhcpLeases[key]; !ok {
		return dhcpStaticLeaseNotFoundErr()
	}

	delete(c.dhcpLeases, key)
	return nil
}

// GetLanConfig returns the current Freebox LAN configuration.
func (c *Client) GetLanConfig(ctx context.Context) (types.LanConfig, error) {
	if err := c.checkError(ctx, "GetLanConfig"); err != nil {
		return types.LanConfig{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.lanConfig, nil
}

// UpdateLanConfig replaces the Freebox LAN configuration and returns the
// updated value.
func (c *Client) UpdateLanConfig(ctx context.Context, payload types.LanConfig) (types.LanConfig, error) {
	if err := c.checkError(ctx, "UpdateLanConfig"); err != nil {
		return types.LanConfig{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.lanConfig = payload
	return c.lanConfig, nil
}

// ListLanInterfaceInfo returns all LAN interfaces sorted by name with live
// host counts.
func (c *Client) ListLanInterfaceInfo(ctx context.Context) ([]types.LanInfo, error) {
	if err := c.checkError(ctx, "ListLanInterfaceInfo"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	names := make([]string, 0, len(c.lanInterfaces))
	for name := range c.lanInterfaces {
		names = append(names, name)
	}
	sort.Strings(names)

	result := make([]types.LanInfo, 0, len(names))
	for _, name := range names {
		result = append(result, types.LanInfo{
			Name:      name,
			HostCount: len(c.lanInterfaces[name]),
		})
	}

	return result, nil
}

// GetLanInterface returns all hosts on the named LAN interface sorted by host
// ID, or client.ErrInterfaceNotFound if the interface does not exist.
func (c *Client) GetLanInterface(ctx context.Context, name string) ([]types.LanInterfaceHost, error) {
	if err := c.checkError(ctx, "GetLanInterface"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	hosts, ok := c.lanInterfaces[name]
	if !ok {
		return nil, client.ErrInterfaceNotFound
	}

	ids := make([]string, 0, len(hosts))
	for id := range hosts {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	result := make([]types.LanInterfaceHost, 0, len(ids))
	for _, id := range ids {
		result = append(result, cloneLanHost(hosts[id]))
	}

	return result, nil
}

// GetLanInterfaceHost returns a single host on interfaceName by identifier, or
// client.ErrInterfaceNotFound / client.ErrInterfaceHostNotFound if missing.
func (c *Client) GetLanInterfaceHost(ctx context.Context, interfaceName, identifier string) (types.LanInterfaceHost, error) {
	if err := c.checkError(ctx, "GetLanInterfaceHost"); err != nil {
		return types.LanInterfaceHost{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	hosts, ok := c.lanInterfaces[interfaceName]
	if !ok {
		return types.LanInterfaceHost{}, client.ErrInterfaceNotFound
	}

	host, ok := hosts[identifier]
	if !ok {
		return types.LanInterfaceHost{}, client.ErrInterfaceHostNotFound
	}

	return cloneLanHost(host), nil
}

// DeleteLanInterfaceHost deletes a host from interfaceName, or returns
// client.ErrInterfaceNotFound / client.ErrInterfaceHostNotFound if missing.
func (c *Client) DeleteLanInterfaceHost(ctx context.Context, interfaceName, identifier string) error {
	if err := c.checkError(ctx, "DeleteLanInterfaceHost"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	hosts, ok := c.lanInterfaces[interfaceName]
	if !ok {
		return client.ErrInterfaceNotFound
	}

	if _, ok := hosts[identifier]; !ok {
		return client.ErrInterfaceHostNotFound
	}

	delete(hosts, identifier)
	return nil
}
