package mock

import (
	"context"

	"github.com/nikolalohinski/free-go/types"
)

// GetSambaConfiguration returns the current Samba netshare configuration.
func (c *Client) GetSambaConfiguration(ctx context.Context) (types.SambaConfiguration, error) {
	if err := c.checkError(ctx, "GetSambaConfiguration"); err != nil {
		return types.SambaConfiguration{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.sambaConfig, nil
}

// UpdateSambaConfiguration updates the Samba netshare configuration from the
// embedded SambaConfiguration struct (treating LoginPassword as write-only).
func (c *Client) UpdateSambaConfiguration(ctx context.Context, payload types.SambaConfigurationPayload) (types.SambaConfiguration, error) {
	if err := c.checkError(ctx, "UpdateSambaConfiguration"); err != nil {
		return types.SambaConfiguration{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.sambaConfig = payload.SambaConfiguration
	return c.sambaConfig, nil
}

// GetAFPConfiguration returns the current AFP netshare configuration.
func (c *Client) GetAFPConfiguration(ctx context.Context) (types.AFPConfiguration, error) {
	if err := c.checkError(ctx, "GetAFPConfiguration"); err != nil {
		return types.AFPConfiguration{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.afpConfig, nil
}

// UpdateAFPConfiguration updates the AFP netshare configuration from the
// embedded AFPConfiguration struct (treating LoginPassword as write-only).
func (c *Client) UpdateAFPConfiguration(ctx context.Context, payload types.AFPConfigurationPayload) (types.AFPConfiguration, error) {
	if err := c.checkError(ctx, "UpdateAFPConfiguration"); err != nil {
		return types.AFPConfiguration{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.afpConfig = payload.AFPConfiguration
	return c.afpConfig, nil
}
