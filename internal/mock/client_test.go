package mock_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/mock"
)

func TestAuthConfigAndSystem(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	// Default APIVersion and SystemInfo.
	apiVer, err := c.APIVersion(ctx)
	if err != nil {
		t.Fatalf("APIVersion: %v", err)
	}
	if apiVer.UID == "" || apiVer.APIVersion == "" {
		t.Fatalf("expected non-empty default APIVersion, got %+v", apiVer)
	}

	sysInfo, err := c.GetSystemInfo(ctx)
	if err != nil {
		t.Fatalf("GetSystemInfo: %v", err)
	}
	if !sysInfo.BoxAuthenticated || sysInfo.DiskStatus != types.DiskStatusActive {
		t.Fatalf("unexpected default system info: %+v", sysInfo)
	}

	// Authorize and Login require appID and privateToken.
	if _, err := c.Authorize(ctx, types.AuthorizationRequest{Name: "tf"}); !errors.Is(err, client.ErrAppIDIsNotSet) {
		t.Fatalf("expected ErrAppIDIsNotSet from Authorize, got %v", err)
	}
	if _, err := c.Login(ctx); !errors.Is(err, client.ErrAppIDIsNotSet) {
		t.Fatalf("expected ErrAppIDIsNotSet from Login, got %v", err)
	}

	c.WithAppID("my-app").WithHTTPClient(http.DefaultClient)
	if _, err := c.Login(ctx); !errors.Is(err, client.ErrPrivateTokenIsNotSet) {
		t.Fatalf("expected ErrPrivateTokenIsNotSet from Login, got %v", err)
	}

	tok, err := c.Authorize(ctx, types.AuthorizationRequest{Name: "tf", Version: "1.0", Device: "host"})
	if err != nil || tok == "" {
		t.Fatalf("expected token from Authorize, got %q, %v", tok, err)
	}

	c.WithPrivateToken(tok)
	perms, err := c.Login(ctx)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if !perms.VM || !perms.Settings || !perms.Explorer {
		t.Fatalf("expected default permissions true, got %+v", perms)
	}

	if err := c.Logout(ctx); err != nil {
		t.Fatalf("Logout: %v", err)
	}

	// Seeding overrides.
	c.SeedAPIVersion(types.APIVersion{UID: "custom-uid", APIVersion: "12.0"})
	c.SeedPermissions(types.Permissions{VM: false, Settings: true})
	c.SeedSystemInfo(types.SystemConfig{FirmwareVersion: "5.0.0", Serial: "SER-99"})

	apiVer, err = c.APIVersion(ctx)
	if err != nil || apiVer.UID != "custom-uid" || apiVer.APIVersion != "12.0" {
		t.Fatalf("seeded APIVersion mismatch: %+v, %v", apiVer, err)
	}
	perms, err = c.Login(ctx)
	if err != nil || perms.VM || !perms.Settings {
		t.Fatalf("seeded Permissions mismatch: %+v, %v", perms, err)
	}
	sysInfo, err = c.GetSystemInfo(ctx)
	if err != nil || sysInfo.FirmwareVersion != "5.0.0" || sysInfo.Serial != "SER-99" {
		t.Fatalf("seeded SystemInfo mismatch: %+v, %v", sysInfo, err)
	}
}

func TestErrorInjectionPrecedenceAndClearing(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	errGlobal := errors.New("global error")
	errOnce := errors.New("once error")
	errPersist := errors.New("persistent error")

	c.SetMethodError("GetSystemInfo", errPersist)
	c.SetMethodErrorOnce("GetSystemInfo", errOnce)
	c.SetErrorHook(func(_ context.Context, method string) error {
		if method == "GetSystemInfo" {
			return errGlobal
		}
		return nil
	})

	// 1. Global hook takes precedence and does not consume the one-shot error.
	if _, err := c.GetSystemInfo(ctx); !errors.Is(err, errGlobal) {
		t.Fatalf("expected global error, got %v", err)
	}

	// Remove global hook: one-shot error fires next.
	c.SetErrorHook(nil)
	if _, err := c.GetSystemInfo(ctx); !errors.Is(err, errOnce) {
		t.Fatalf("expected one-shot error, got %v", err)
	}

	// One-shot is consumed; persistent error fires on subsequent calls.
	if _, err := c.GetSystemInfo(ctx); !errors.Is(err, errPersist) {
		t.Fatalf("expected persistent error, got %v", err)
	}
	if _, err := c.GetSystemInfo(ctx); !errors.Is(err, errPersist) {
		t.Fatalf("expected persistent error again, got %v", err)
	}

	// Clearing persistent error via nil restores normal behavior.
	c.SetMethodError("GetSystemInfo", nil)
	if _, err := c.GetSystemInfo(ctx); err != nil {
		t.Fatalf("expected normal response after clearing method error, got %v", err)
	}

	// ClearErrors wipes all error hooks.
	c.SetErrorHook(func(_ context.Context, _ string) error { return errGlobal })
	c.SetMethodError("APIVersion", errPersist)
	c.SetMethodErrorOnce("GetLanConfig", errOnce)
	c.ClearErrors()

	if _, err := c.APIVersion(ctx); err != nil {
		t.Fatalf("APIVersion should succeed after ClearErrors: %v", err)
	}
	if _, err := c.GetLanConfig(ctx); err != nil {
		t.Fatalf("GetLanConfig should succeed after ClearErrors: %v", err)
	}
}

func TestConcurrentAccessSafety(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := mock.New()
	events, err := c.ListenEvents(ctx, []types.EventDescription{{
		Source: types.EventSourceVM,
		Name:   types.EventStateChanged,
	}})
	if err != nil {
		t.Fatalf("ListenEvents: %v", err)
	}

	go func() {
		for range events {
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			vm, err := c.CreateVirtualMachine(ctx, types.VirtualMachinePayload{
				Name:   "concurrent-vm",
				VCPUs:  1,
				Memory: 256,
			})
			if err != nil {
				t.Errorf("CreateVirtualMachine(%d): %v", idx, err)
				return
			}
			if err := c.StartVirtualMachine(ctx, vm.ID); err != nil {
				t.Errorf("StartVirtualMachine(%d): %v", vm.ID, err)
			}
			if _, err := c.GetVirtualMachineInfo(ctx); err != nil {
				t.Errorf("GetVirtualMachineInfo: %v", err)
			}
			if err := c.StopVirtualMachine(ctx, vm.ID); err != nil {
				t.Errorf("StopVirtualMachine(%d): %v", vm.ID, err)
			}
			if _, err := c.ListVirtualMachines(ctx); err != nil {
				t.Errorf("ListVirtualMachines: %v", err)
			}
			c.SeedFile("/Freebox/concurrent/file.txt", []byte("data"), "text/plain")
			if _, err := c.GetFileInfo(ctx, "/Freebox/concurrent/file.txt"); err != nil {
				t.Errorf("GetFileInfo: %v", err)
			}
		}(i)
	}
	wg.Wait()
}
