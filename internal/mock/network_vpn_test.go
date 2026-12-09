package mock_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/mock"
)

func TestPortForwardingAndLanBrowser(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	c.SeedLanInterface("pub", types.LanInterfaceHost{
		ID:          "ether-aa:bb:cc:dd:ee:01",
		PrimaryName: "nas",
		L2Ident:     types.L2Ident{ID: "AA:BB:CC:DD:EE:01", Type: types.MacAddress},
		L3Connectivities: []types.LanHostL3Connectivity{
			{Address: "192.168.1.50", Active: true, Reachable: true, Type: types.IPV4},
		},
	})

	// LAN config get/update.
	lanCfg, err := c.GetLanConfig(ctx)
	if err != nil || lanCfg.Mode != types.LanModeRouter {
		t.Fatalf("unexpected default LanConfig: %+v, %v", lanCfg, err)
	}
	lanCfg.Name = "My Freebox"
	updatedLanCfg, err := c.UpdateLanConfig(ctx, lanCfg)
	if err != nil || updatedLanCfg.Name != "My Freebox" {
		t.Fatalf("UpdateLanConfig mismatch: %+v, %v", updatedLanCfg, err)
	}

	// LAN browser.
	ifaces, err := c.ListLanInterfaceInfo(ctx)
	if err != nil || len(ifaces) != 1 || ifaces[0].Name != "pub" || ifaces[0].HostCount != 1 {
		t.Fatalf("ListLanInterfaceInfo: %+v, %v", ifaces, err)
	}
	hosts, err := c.GetLanInterface(ctx, "pub")
	if err != nil || len(hosts) != 1 || hosts[0].PrimaryName != "nas" {
		t.Fatalf("GetLanInterface: %+v, %v", hosts, err)
	}
	if _, err := c.GetLanInterface(ctx, "missing"); !errors.Is(err, client.ErrInterfaceNotFound) {
		t.Fatalf("expected ErrInterfaceNotFound, got %v", err)
	}
	host, err := c.GetLanInterfaceHost(ctx, "pub", "ether-aa:bb:cc:dd:ee:01")
	if err != nil || host.PrimaryName != "nas" {
		t.Fatalf("GetLanInterfaceHost: %+v, %v", host, err)
	}
	if _, err := c.GetLanInterfaceHost(ctx, "pub", "unknown"); !errors.Is(err, client.ErrInterfaceHostNotFound) {
		t.Fatalf("expected ErrInterfaceHostNotFound, got %v", err)
	}

	// Port forwarding CRUD with SourceIP default and LAN host enrichment.
	enabled := true
	rule, err := c.CreatePortForwardingRule(ctx, types.PortForwardingRulePayload{
		Enabled:      &enabled,
		IPProtocol:   types.TCP,
		WanPortStart: 8080,
		WanPortEnd:   8080,
		LanIP:        "192.168.1.50",
		LanPort:      80,
		Comment:      "web",
	})
	if err != nil {
		t.Fatalf("CreatePortForwardingRule: %v", err)
	}
	if rule.ID == 0 || rule.SourceIP != "0.0.0.0" || !rule.Valid || rule.Hostname != "nas" || rule.Host == nil {
		t.Fatalf("unexpected port forwarding rule: %+v", rule)
	}

	// Mutating local pointer must not affect stored rule.
	enabled = false
	fetched, err := c.GetPortForwardingRule(ctx, rule.ID)
	if err != nil || fetched.Enabled == nil || !*fetched.Enabled {
		t.Fatalf("expected stored Enabled=true, got %+v, %v", fetched, err)
	}

	// Update, List, Delete.
	disabled := false
	updatedRule, err := c.UpdatePortForwardingRule(ctx, rule.ID, types.PortForwardingRulePayload{
		Enabled:      &disabled,
		IPProtocol:   types.UDP,
		WanPortStart: 51820,
		WanPortEnd:   51820,
		LanIP:        "192.168.1.99",
		LanPort:      51820,
		SourceIP:     "203.0.113.10",
	})
	if err != nil || updatedRule.SourceIP != "203.0.113.10" || updatedRule.Host != nil {
		t.Fatalf("UpdatePortForwardingRule mismatch: %+v, %v", updatedRule, err)
	}
	rules, err := c.ListPortForwardingRules(ctx)
	if err != nil || len(rules) != 1 {
		t.Fatalf("ListPortForwardingRules: %+v, %v", rules, err)
	}
	if err := c.DeletePortForwardingRule(ctx, rule.ID); err != nil {
		t.Fatalf("DeletePortForwardingRule: %v", err)
	}
	if _, err := c.GetPortForwardingRule(ctx, rule.ID); !errors.Is(err, client.ErrPortForwardingRuleNotFound) {
		t.Fatalf("expected ErrPortForwardingRuleNotFound, got %v", err)
	}

	// DeleteLanInterfaceHost updates HostCount and returns proper not-found errors.
	if err := c.DeleteLanInterfaceHost(ctx, "pub", "ether-aa:bb:cc:dd:ee:01"); err != nil {
		t.Fatalf("DeleteLanInterfaceHost: %v", err)
	}
	if err := c.DeleteLanInterfaceHost(ctx, "pub", "ether-aa:bb:cc:dd:ee:01"); !errors.Is(err, client.ErrInterfaceHostNotFound) {
		t.Fatalf("expected ErrInterfaceHostNotFound on second delete, got %v", err)
	}
	ifaces, err = c.ListLanInterfaceInfo(ctx)
	if err != nil || ifaces[0].HostCount != 0 {
		t.Fatalf("expected HostCount=0 after delete, got %d", ifaces[0].HostCount)
	}
}

func TestDHCPStaticLeases(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	// Create with lowercase MAC and empty hostname -> normalized uppercase MAC, hostname defaults to MAC.
	host, err := c.CreateDHCPStaticLease(ctx, types.DHCPStaticLeasePayload{
		Mac:     "aa:bb:cc:11:22:33",
		IP:      "192.168.1.42",
		Comment: "server",
	})
	if err != nil {
		t.Fatalf("CreateDHCPStaticLease: %v", err)
	}
	if host.ID != "AA:BB:CC:11:22:33" {
		t.Fatalf("expected uppercase host ID, got %q", host.ID)
	}

	// Round-trip lookup via host.ID and via lowercase MAC.
	lease, err := c.GetDHCPStaticLease(ctx, host.ID)
	if err != nil || lease.Hostname != "AA:BB:CC:11:22:33" || lease.IP != "192.168.1.42" {
		t.Fatalf("GetDHCPStaticLease mismatch: %+v, %v", lease, err)
	}
	if _, err := c.GetDHCPStaticLease(ctx, "aa:bb:cc:11:22:33"); err != nil {
		t.Fatalf("expected case-insensitive MAC lookup to succeed: %v", err)
	}

	// Update lease.
	updHost, err := c.UpdateDHCPStaticLease(ctx, "aa:bb:cc:11:22:33", types.DHCPStaticLeasePayload{
		IP:       "192.168.1.43",
		Hostname: "my-server",
		Comment:  "updated",
	})
	if err != nil || updHost.ID != "AA:BB:CC:11:22:33" {
		t.Fatalf("UpdateDHCPStaticLease mismatch: %+v, %v", updHost, err)
	}
	lease, err = c.GetDHCPStaticLease(ctx, updHost.ID)
	if err != nil || lease.IP != "192.168.1.43" || lease.Hostname != "my-server" || lease.Comment != "updated" {
		t.Fatalf("updated lease mismatch: %+v, %v", lease, err)
	}

	leases, err := c.ListDHCPStaticLease(ctx)
	if err != nil || len(leases) != 1 {
		t.Fatalf("ListDHCPStaticLease: %+v, %v", leases, err)
	}

	// Delete and verify dual error: ErrDHCPStaticLeaseNotFound AND APIError{Code: "noent"}.
	if err := c.DeleteDHCPStaticLease(ctx, "aa:bb:cc:11:22:33"); err != nil {
		t.Fatalf("DeleteDHCPStaticLease: %v", err)
	}
	_, err = c.GetDHCPStaticLease(ctx, "AA:BB:CC:11:22:33")
	if !errors.Is(err, client.ErrDHCPStaticLeaseNotFound) {
		t.Fatalf("expected errors.Is(err, ErrDHCPStaticLeaseNotFound), got %v", err)
	}
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "noent" {
		t.Fatalf("expected APIError{Code: %q}, got %v", "noent", err)
	}
}

func TestVPNServersAndUsers(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	// All 3 built-in slots exist.
	for _, id := range []types.VPNServerID{
		types.VPNServerIDPPTP,
		types.VPNServerIDOpenVPNRouted,
		types.VPNServerIDOpenVPNBridge,
	} {
		cfg, err := c.GetVPNServerConfig(ctx, id)
		if err != nil || cfg.ID != id {
			t.Fatalf("GetVPNServerConfig(%s): %+v, %v", id, cfg, err)
		}
	}

	// Unknown server ID returns APIError{Code: "noent"}.
	_, err := c.GetVPNServerConfig(ctx, types.VPNServerID("unknown"))
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "noent" {
		t.Fatalf("expected noent for unknown VPN server, got %v", err)
	}

	// Updating openvpn_routed preserves read-only fields and preserves existing Cipher when omitted.
	before, err := c.GetVPNServerConfig(ctx, types.VPNServerIDOpenVPNRouted)
	if err != nil {
		t.Fatalf("GetVPNServerConfig openvpn_routed: %v", err)
	}
	after, err := c.UpdateVPNServerConfig(ctx, types.VPNServerIDOpenVPNRouted, types.VPNServerConfig{
		ID:         types.VPNServerIDPPTP, // Read-only: must be ignored.
		Enabled:    true,
		EnableIPv4: true,
		EnableIPv6: true,
		Port:       11940,
		MinPort:    9999, // Read-only: must be ignored.
		ConfOpenVPN: &types.OpenVPNConfig{
			Cipher:          "", // Omitted: existing cipher preserved.
			DisableFragment: true,
			UseTCP:          true,
		},
	})
	if err != nil {
		t.Fatalf("UpdateVPNServerConfig openvpn_routed: %v", err)
	}
	if after.ID != types.VPNServerIDOpenVPNRouted || after.MinPort != before.MinPort || after.IPStart != before.IPStart {
		t.Fatalf("read-only VPN server fields were overwritten: %+v", after)
	}
	if after.ConfOpenVPN == nil || after.ConfOpenVPN.Cipher != before.ConfOpenVPN.Cipher || !after.ConfOpenVPN.UseTCP || after.Port != 11940 {
		t.Fatalf("OpenVPN settings mismatch: %+v", after)
	}

	// Updating pptp keeps ConfOpenVPN == nil even if caller passed one.
	pptpAfter, err := c.UpdateVPNServerConfig(ctx, types.VPNServerIDPPTP, types.VPNServerConfig{
		Enabled:     true,
		ConfOpenVPN: &types.OpenVPNConfig{Cipher: types.OpenVPNCipherAES128},
	})
	if err != nil || !pptpAfter.Enabled || pptpAfter.ConfOpenVPN != nil {
		t.Fatalf("PPTP update mismatch: %+v, %v", pptpAfter, err)
	}

	// VPN Users CRUD, write-only password, exact == client.ErrVPNUserNotFound check.
	created, err := c.CreateVPNUser(ctx, types.VPNUserPayload{
		Login:       "alice",
		Password:    "super-secret",
		Description: "Alice laptop",
	})
	if err != nil || created.Login != "alice" || created.Password != "" {
		t.Fatalf("CreateVPNUser mismatch: %+v, %v", created, err)
	}

	// Duplicate returns APIError{Code: "exists"}.
	_, err = c.CreateVPNUser(ctx, types.VPNUserPayload{Login: "alice", Password: "x"})
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.Code != "exists" {
		t.Fatalf("expected exists error for duplicate VPN user, got %v", err)
	}

	ovpn, err := c.GetVPNUserClientConfig(ctx, "alice")
	if err != nil || !strings.Contains(ovpn, "proto tcp") || !strings.Contains(ovpn, "11940") || !strings.Contains(ovpn, "alice") {
		t.Fatalf("unexpected OVPN config: %q, %v", ovpn, err)
	}

	updatedUser, err := c.UpdateVPNUser(ctx, "alice", types.VPNUserPayload{
		Login:       "alice",
		Password:    "new-secret",
		Description: "Updated desc",
	})
	if err != nil || updatedUser.Description != "Updated desc" || updatedUser.Password != "" {
		t.Fatalf("UpdateVPNUser mismatch: %+v, %v", updatedUser, err)
	}

	users, err := c.ListVPNUsers(ctx)
	if err != nil || len(users) != 1 || users[0].Password != "" {
		t.Fatalf("ListVPNUsers mismatch: %+v, %v", users, err)
	}

	if err := c.DeleteVPNUser(ctx, "alice"); err != nil {
		t.Fatalf("DeleteVPNUser: %v", err)
	}
	// Exact == equality required by resource_vpn_user.go.
	if _, err := c.GetVPNUser(ctx, "alice"); err != client.ErrVPNUserNotFound {
		t.Fatalf("expected exact client.ErrVPNUserNotFound, got %v", err)
	}
	if _, err := c.UpdateVPNUser(ctx, "alice", types.VPNUserPayload{}); err != client.ErrVPNUserNotFound {
		t.Fatalf("expected exact client.ErrVPNUserNotFound on Update, got %v", err)
	}
	if err := c.DeleteVPNUser(ctx, "alice"); err != client.ErrVPNUserNotFound {
		t.Fatalf("expected exact client.ErrVPNUserNotFound on Delete, got %v", err)
	}
	if _, err := c.GetVPNUserClientConfig(ctx, "alice"); err != client.ErrVPNUserNotFound {
		t.Fatalf("expected exact client.ErrVPNUserNotFound on ClientConfig, got %v", err)
	}
}

func TestNetshareProfilesAndNetworkControl(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	// Samba & AFP.
	samba, err := c.GetSambaConfiguration(ctx)
	if err != nil || !samba.FileShareEnabled {
		t.Fatalf("GetSambaConfiguration: %+v, %v", samba, err)
	}
	updatedSamba, err := c.UpdateSambaConfiguration(ctx, types.SambaConfigurationPayload{
		SambaConfiguration: types.SambaConfiguration{
			FileShareEnabled:  true,
			PrintShareEnabled: true,
			LogonEnabled:      true,
			LogonUser:         "admin",
			Workgroup:         "HOME",
			V2Enabled:         true,
		},
		LoginPassword: "secret",
	})
	if err != nil || updatedSamba.Workgroup != "HOME" || !updatedSamba.PrintShareEnabled {
		t.Fatalf("UpdateSambaConfiguration: %+v, %v", updatedSamba, err)
	}

	afp, err := c.GetAFPConfiguration(ctx)
	if err != nil || afp.LoginName == "" {
		t.Fatalf("GetAFPConfiguration: %+v, %v", afp, err)
	}
	updatedAFP, err := c.UpdateAFPConfiguration(ctx, types.AFPConfigurationPayload{
		AFPConfiguration: types.AFPConfiguration{
			Enabled:    true,
			GuestAllow: "yes",
			ServerType: types.NetshareAFPServerTypeMacMini,
			LoginName:  "macuser",
		},
		LoginPassword: "secret",
	})
	if err != nil || !updatedAFP.Enabled || updatedAFP.ServerType != types.NetshareAFPServerTypeMacMini {
		t.Fatalf("UpdateAFPConfiguration: %+v, %v", updatedAFP, err)
	}

	// Profiles.
	c.SeedProfile(types.Profile{ID: 2, Name: "Kids", Icon: "/icons/kids.png"})
	c.SeedProfile(types.Profile{ID: 1, Name: "Adults", Icon: "/icons/adults.png"})
	profiles, err := c.ListProfiles(ctx)
	if err != nil || len(profiles) != 2 || profiles[0].ID != 1 || profiles[1].ID != 2 {
		t.Fatalf("ListProfiles: %+v, %v", profiles, err)
	}

	// Network Control with derived LAN hosts and CurrentMode calculation.
	c.SeedLanInterface("pub", types.LanInterfaceHost{
		ID:          "ether-11:22:33:44:55:66",
		PrimaryName: "tablet",
		L2Ident:     types.L2Ident{ID: "11:22:33:44:55:66", Type: types.MacAddress},
	})
	c.SeedNetworkControl(types.NetworkControlInfo{
		ProfileID:    2,
		RuleMode:     types.RuleModeAllowed,
		CurrentMode:  types.RuleModeAllowed,
		OverrideMode: types.RuleModeDenied,
		Macs:         []string{"11:22:33:44:55:66"},
		Resolution:   30,
	})

	ncList, err := c.ListNetworkControl(ctx)
	if err != nil || len(ncList) != 1 || len(ncList[0].Hosts) != 1 || ncList[0].Hosts[0].PrimaryName != "tablet" {
		t.Fatalf("ListNetworkControl derived hosts mismatch: %+v, %v", ncList, err)
	}

	nc, err := c.UpdateNetworkControl(ctx, types.NetworkControlPayload{
		ProfileID:    2,
		Override:     true,
		OverrideMode: types.RuleModeDenied,
		RuleMode:     types.RuleModeAllowed,
		Macs:         []string{"11:22:33:44:55:66"},
	})
	if err != nil || nc.CurrentMode != types.RuleModeDenied || !nc.Override {
		t.Fatalf("UpdateNetworkControl override=true mismatch: %+v, %v", nc, err)
	}

	nc, err = c.UpdateNetworkControl(ctx, types.NetworkControlPayload{
		ProfileID:    2,
		Override:     false,
		OverrideMode: types.RuleModeDenied,
		RuleMode:     types.RuleModeWebOnly,
	})
	if err != nil || nc.CurrentMode != types.RuleModeWebOnly || nc.Override {
		t.Fatalf("UpdateNetworkControl override=false mismatch: %+v, %v", nc, err)
	}

	if _, err := c.GetNetworkControl(ctx, 999); !errors.Is(err, client.ErrNetworkControlNotFound) {
		t.Fatalf("expected ErrNetworkControlNotFound, got %v", err)
	}
	if _, err := c.UpdateNetworkControl(ctx, types.NetworkControlPayload{ProfileID: 999}); !errors.Is(err, client.ErrNetworkControlNotFound) {
		t.Fatalf("expected ErrNetworkControlNotFound on Update, got %v", err)
	}
}
