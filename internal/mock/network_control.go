package mock

import (
	"context"
	"sort"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

func cloneNetworkControl(info types.NetworkControlInfo) types.NetworkControlInfo {
	out := info
	if info.Macs != nil {
		out.Macs = make([]string, len(info.Macs))
		copy(out.Macs, info.Macs)
	}
	if info.Hosts != nil {
		out.Hosts = make([]types.LanInterfaceHost, len(info.Hosts))
		for i, h := range info.Hosts {
			out.Hosts[i] = cloneLanHost(h)
		}
	}
	if info.CustomDayRanges != nil {
		out.CustomDayRanges = make([]types.DayRange, len(info.CustomDayRanges))
		copy(out.CustomDayRanges, info.CustomDayRanges)
	}
	return out
}

func (c *Client) resolveNetworkControlLocked(info types.NetworkControlInfo) types.NetworkControlInfo {
	out := cloneNetworkControl(info)
	if len(out.Hosts) == 0 && len(out.Macs) > 0 {
		derived := make([]types.LanInterfaceHost, 0, len(out.Macs))
		for _, mac := range out.Macs {
			if host := c.findHostByMACLocked(mac); host != nil {
				derived = append(derived, *host)
			}
		}
		if len(derived) > 0 {
			out.Hosts = derived
		}
	}
	return out
}

// ListProfiles returns all seeded user profiles sorted by ProfileID.
func (c *Client) ListProfiles(ctx context.Context) ([]types.Profile, error) {
	if err := c.checkError(ctx, "ListProfiles"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]types.ProfileID, 0, len(c.profiles))
	for id := range c.profiles {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	result := make([]types.Profile, 0, len(ids))
	for _, id := range ids {
		result = append(result, c.profiles[id])
	}

	return result, nil
}

// ListNetworkControl returns all network control configurations sorted by
// ProfileID.
func (c *Client) ListNetworkControl(ctx context.Context) ([]types.NetworkControlInfo, error) {
	if err := c.checkError(ctx, "ListNetworkControl"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]types.ProfileID, 0, len(c.networkControls))
	for id := range c.networkControls {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	result := make([]types.NetworkControlInfo, 0, len(ids))
	for _, id := range ids {
		result = append(result, c.resolveNetworkControlLocked(c.networkControls[id]))
	}

	return result, nil
}

// GetNetworkControl returns the network control configuration for identifier,
// or client.ErrNetworkControlNotFound if it does not exist.
func (c *Client) GetNetworkControl(ctx context.Context, identifier int64) (types.NetworkControlInfo, error) {
	if err := c.checkError(ctx, "GetNetworkControl"); err != nil {
		return types.NetworkControlInfo{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	info, ok := c.networkControls[identifier]
	if !ok {
		return types.NetworkControlInfo{}, client.ErrNetworkControlNotFound
	}

	return c.resolveNetworkControlLocked(info), nil
}

// UpdateNetworkControl updates an existing network control entry and recomputes
// CurrentMode from Override and OverrideMode/RuleMode. Returns
// client.ErrNetworkControlNotFound if payload.ProfileID does not exist.
func (c *Client) UpdateNetworkControl(ctx context.Context, payload types.NetworkControlPayload) (types.NetworkControlInfo, error) {
	if err := c.checkError(ctx, "UpdateNetworkControl"); err != nil {
		return types.NetworkControlInfo{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, ok := c.networkControls[payload.ProfileID]
	if !ok {
		return types.NetworkControlInfo{}, client.ErrNetworkControlNotFound
	}

	updated := cloneNetworkControl(existing)
	if payload.NextChange != 0 {
		updated.NextChange = payload.NextChange
	}
	updated.Override = payload.Override
	updated.OverrideMode = payload.OverrideMode
	updated.OverrideUntil = payload.OverrideUntil
	if payload.RuleMode != "" {
		updated.RuleMode = payload.RuleMode
	}
	if payload.Resolution != 0 {
		updated.Resolution = payload.Resolution
	}
	if payload.Macs != nil {
		updated.Macs = make([]string, len(payload.Macs))
		copy(updated.Macs, payload.Macs)
		updated.Hosts = nil
	}
	if payload.CustomDayRanges != nil {
		updated.CustomDayRanges = make([]types.DayRange, len(payload.CustomDayRanges))
		copy(updated.CustomDayRanges, payload.CustomDayRanges)
	}

	if updated.Override {
		updated.CurrentMode = updated.OverrideMode
	} else {
		updated.CurrentMode = updated.RuleMode
	}

	c.networkControls[payload.ProfileID] = updated
	return c.resolveNetworkControlLocked(updated), nil
}
