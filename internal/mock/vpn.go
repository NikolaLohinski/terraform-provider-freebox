package mock

import (
	"context"
	"fmt"
	"sort"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

type vpnUserEntry struct {
	login       string
	password    string
	description string
}

func cloneVPNServerConfig(cfg types.VPNServerConfig) types.VPNServerConfig {
	out := cfg
	if cfg.ConfOpenVPN != nil {
		ovpn := *cfg.ConfOpenVPN
		out.ConfOpenVPN = &ovpn
	}
	return out
}

// GetVPNServerConfig returns the configuration for the built-in VPN server slot
// identified by id (pptp, openvpn_routed, or openvpn_bridge).
func (c *Client) GetVPNServerConfig(ctx context.Context, id types.VPNServerID) (types.VPNServerConfig, error) {
	if err := c.checkError(ctx, "GetVPNServerConfig"); err != nil {
		return types.VPNServerConfig{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	cfg, ok := c.vpnServers[id]
	if !ok {
		return types.VPNServerConfig{}, &client.APIError{
			Code:    "noent",
			Message: fmt.Sprintf("unknown vpn server %q", id),
		}
	}

	return cloneVPNServerConfig(cfg), nil
}

// UpdateVPNServerConfig updates mutable settings of the built-in VPN server
// slot identified by id while preserving read-only fields (ID, Type, MinPort,
// MaxPort, IPStart, IPEnd, IP6Start, IP6End) and OpenVPN cipher defaults.
func (c *Client) UpdateVPNServerConfig(ctx context.Context, id types.VPNServerID, payload types.VPNServerConfig) (types.VPNServerConfig, error) {
	if err := c.checkError(ctx, "UpdateVPNServerConfig"); err != nil {
		return types.VPNServerConfig{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, ok := c.vpnServers[id]
	if !ok {
		return types.VPNServerConfig{}, &client.APIError{
			Code:    "noent",
			Message: fmt.Sprintf("unknown vpn server %q", id),
		}
	}

	updated := cloneVPNServerConfig(existing)
	updated.Enabled = payload.Enabled
	updated.EnableIPv4 = payload.EnableIPv4
	updated.EnableIPv6 = payload.EnableIPv6

	if existing.Type == types.VPNServerTypeOpenVPN {
		if payload.Port != 0 {
			updated.Port = payload.Port
		}
		if payload.ConfOpenVPN != nil {
			ovpn := *payload.ConfOpenVPN
			if ovpn.Cipher == "" && existing.ConfOpenVPN != nil {
				ovpn.Cipher = existing.ConfOpenVPN.Cipher
			}
			updated.ConfOpenVPN = &ovpn
		}
	} else {
		updated.ConfOpenVPN = nil
	}

	c.vpnServers[id] = updated
	return cloneVPNServerConfig(updated), nil
}

// ListVPNUsers returns all VPN users sorted by login, with write-only passwords
// omitted.
func (c *Client) ListVPNUsers(ctx context.Context) ([]types.VPNUser, error) {
	if err := c.checkError(ctx, "ListVPNUsers"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	logins := make([]string, 0, len(c.vpnUsers))
	for login := range c.vpnUsers {
		logins = append(logins, login)
	}
	sort.Strings(logins)

	result := make([]types.VPNUser, 0, len(logins))
	for _, login := range logins {
		u := c.vpnUsers[login]
		result = append(result, types.VPNUser{
			VPNUserPayload: types.VPNUserPayload{
				Login:       u.login,
				Description: u.description,
			},
		})
	}

	return result, nil
}

// GetVPNUser returns the VPN user with the given login (omitting the write-only
// password), or client.ErrVPNUserNotFound directly if missing.
func (c *Client) GetVPNUser(ctx context.Context, login string) (types.VPNUser, error) {
	if err := c.checkError(ctx, "GetVPNUser"); err != nil {
		return types.VPNUser{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	u, ok := c.vpnUsers[login]
	if !ok {
		return types.VPNUser{}, client.ErrVPNUserNotFound
	}

	return types.VPNUser{
		VPNUserPayload: types.VPNUserPayload{
			Login:       u.login,
			Description: u.description,
		},
	}, nil
}

// CreateVPNUser creates a new VPN user account. Returns *client.APIError with
// Code == "exists" if a user with the same login already exists.
func (c *Client) CreateVPNUser(ctx context.Context, payload types.VPNUserPayload) (types.VPNUser, error) {
	if err := c.checkError(ctx, "CreateVPNUser"); err != nil {
		return types.VPNUser{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.vpnUsers[payload.Login]; exists {
		return types.VPNUser{}, &client.APIError{
			Code:    "exists",
			Message: fmt.Sprintf("vpn user %q already exists", payload.Login),
		}
	}

	c.vpnUsers[payload.Login] = vpnUserEntry{
		login:       payload.Login,
		password:    payload.Password,
		description: payload.Description,
	}

	return types.VPNUser{
		VPNUserPayload: types.VPNUserPayload{
			Login:       payload.Login,
			Description: payload.Description,
		},
	}, nil
}

// UpdateVPNUser updates an existing VPN user's password and description, or
// returns client.ErrVPNUserNotFound directly if missing.
func (c *Client) UpdateVPNUser(ctx context.Context, login string, payload types.VPNUserPayload) (types.VPNUser, error) {
	if err := c.checkError(ctx, "UpdateVPNUser"); err != nil {
		return types.VPNUser{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, ok := c.vpnUsers[login]
	if !ok {
		return types.VPNUser{}, client.ErrVPNUserNotFound
	}

	if payload.Password != "" {
		existing.password = payload.Password
	}
	if payload.Description != "" {
		existing.description = payload.Description
	}
	c.vpnUsers[login] = existing

	return types.VPNUser{
		VPNUserPayload: types.VPNUserPayload{
			Login:       existing.login,
			Description: existing.description,
		},
	}, nil
}

// DeleteVPNUser removes the VPN user with the given login, or returns
// client.ErrVPNUserNotFound directly if missing.
func (c *Client) DeleteVPNUser(ctx context.Context, login string) error {
	if err := c.checkError(ctx, "DeleteVPNUser"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.vpnUsers[login]; !ok {
		return client.ErrVPNUserNotFound
	}

	delete(c.vpnUsers, login)
	return nil
}

// GetVPNUserClientConfig returns a deterministic OpenVPN (.ovpn) client
// configuration for login, or client.ErrVPNUserNotFound directly if missing.
func (c *Client) GetVPNUserClientConfig(ctx context.Context, login string) (string, error) {
	if err := c.checkError(ctx, "GetVPNUserClientConfig"); err != nil {
		return "", err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	if _, ok := c.vpnUsers[login]; !ok {
		return "", client.ErrVPNUserNotFound
	}

	serverCfg := c.vpnServers[types.VPNServerIDOpenVPNRouted]
	proto := "udp"
	cipher := string(types.OpenVPNCipherAES256)
	port := serverCfg.Port
	if port == 0 {
		port = 1194
	}
	if serverCfg.ConfOpenVPN != nil {
		if serverCfg.ConfOpenVPN.UseTCP {
			proto = "tcp"
		}
		if serverCfg.ConfOpenVPN.Cipher != "" {
			cipher = string(serverCfg.ConfOpenVPN.Cipher)
		}
	}

	return fmt.Sprintf(
		"client\ndev tun\nproto %s\nremote %s %d\ncipher %s\nauth-user-pass\n# user: %s\n",
		proto,
		c.apiVersion.APIDomain,
		port,
		cipher,
		login,
	), nil
}
