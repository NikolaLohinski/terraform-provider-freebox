package mock

import (
	"context"
	"fmt"
	"sort"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

const maxVirtualMachineNameLength = 30

func cloneVM(vm types.VirtualMachine) types.VirtualMachine {
	out := vm
	if vm.BindUSBPorts != nil {
		out.BindUSBPorts = make(types.BindUSBPorts, len(vm.BindUSBPorts))
		copy(out.BindUSBPorts, vm.BindUSBPorts)
	}
	return out
}

func cloneVMInfo(info types.VirtualMachinesInfo) types.VirtualMachinesInfo {
	out := info
	if info.SATAPorts != nil {
		out.SATAPorts = make([]string, len(info.SATAPorts))
		copy(out.SATAPorts, info.SATAPorts)
	}
	if info.USBPorts != nil {
		out.USBPorts = make([]string, len(info.USBPorts))
		copy(out.USBPorts, info.USBPorts)
	}
	return out
}

// GetVirtualMachineInfo returns host virtual machine capacity metadata,
// accounting for CPUs and memory consumed by currently running VMs.
func (c *Client) GetVirtualMachineInfo(ctx context.Context) (types.VirtualMachinesInfo, error) {
	if err := c.checkError(ctx, "GetVirtualMachineInfo"); err != nil {
		return types.VirtualMachinesInfo{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	info := cloneVMInfo(c.vmInfo)
	var runningCPUs, runningMemory int64
	for _, vm := range c.vms {
		if vm.Status == types.RunningStatus || vm.Status == types.StartingStatus {
			runningCPUs += vm.VCPUs
			runningMemory += vm.Memory
		}
	}
	info.UsedCPUs += runningCPUs
	info.UsedMemory += runningMemory

	return info, nil
}

// GetVirtualMachineDistributions returns the seeded or default list of VM
// distributions.
func (c *Client) GetVirtualMachineDistributions(ctx context.Context) ([]types.VirtualMachineDistribution, error) {
	if err := c.checkError(ctx, "GetVirtualMachineDistributions"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	out := make([]types.VirtualMachineDistribution, len(c.vmDistributions))
	copy(out, c.vmDistributions)
	return out, nil
}

// ListVirtualMachines returns all virtual machines sorted by ID.
func (c *Client) ListVirtualMachines(ctx context.Context) ([]types.VirtualMachine, error) {
	if err := c.checkError(ctx, "ListVirtualMachines"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]int64, 0, len(c.vms))
	for id := range c.vms {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	result := make([]types.VirtualMachine, 0, len(ids))
	for _, id := range ids {
		result = append(result, cloneVM(c.vms[id]))
	}

	return result, nil
}

// CreateVirtualMachine creates a new stopped virtual machine with an
// auto-incremented ID and deterministic MAC address. Returns
// client.ErrVirtualMachineNameTooLong if payload.Name exceeds 30 characters.
func (c *Client) CreateVirtualMachine(ctx context.Context, payload types.VirtualMachinePayload) (types.VirtualMachine, error) {
	if err := c.checkError(ctx, "CreateVirtualMachine"); err != nil {
		return types.VirtualMachine{}, err
	}

	if len(payload.Name) > maxVirtualMachineNameLength {
		return types.VirtualMachine{}, client.ErrVirtualMachineNameTooLong
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.nextVMID++
	id := c.nextVMID
	vm := types.VirtualMachine{
		VirtualMachinePayload: payload,
		ID:                    id,
		Mac:                   fmt.Sprintf("52:54:00:00:%02X:%02X", (id>>8)&0xff, id&0xff),
		Status:                types.StoppedStatus,
	}
	if vm.OS == "" {
		vm.OS = types.UnknownOS
	}
	vm = cloneVM(vm)
	c.vms[id] = vm

	return cloneVM(vm), nil
}

// GetVirtualMachine returns the virtual machine with the given ID, or
// client.ErrVirtualMachineNotFound if it does not exist.
func (c *Client) GetVirtualMachine(ctx context.Context, identifier int64) (types.VirtualMachine, error) {
	if err := c.checkError(ctx, "GetVirtualMachine"); err != nil {
		return types.VirtualMachine{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	vm, ok := c.vms[identifier]
	if !ok {
		return types.VirtualMachine{}, client.ErrVirtualMachineNotFound
	}

	return cloneVM(vm), nil
}

// UpdateVirtualMachine updates the configuration of an existing virtual
// machine, preserving its ID, MAC address, and current power status.
func (c *Client) UpdateVirtualMachine(ctx context.Context, identifier int64, payload types.VirtualMachinePayload) (types.VirtualMachine, error) {
	if err := c.checkError(ctx, "UpdateVirtualMachine"); err != nil {
		return types.VirtualMachine{}, err
	}

	if len(payload.Name) > maxVirtualMachineNameLength {
		return types.VirtualMachine{}, client.ErrVirtualMachineNameTooLong
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	existing, ok := c.vms[identifier]
	if !ok {
		return types.VirtualMachine{}, client.ErrVirtualMachineNotFound
	}

	updated := types.VirtualMachine{
		VirtualMachinePayload: payload,
		ID:                    existing.ID,
		Mac:                   existing.Mac,
		Status:                existing.Status,
	}
	if updated.OS == "" {
		updated.OS = existing.OS
	}
	updated = cloneVM(updated)
	c.vms[identifier] = updated

	return cloneVM(updated), nil
}

// DeleteVirtualMachine deletes the virtual machine with the given ID, or
// returns client.ErrVirtualMachineNotFound if it does not exist.
func (c *Client) DeleteVirtualMachine(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "DeleteVirtualMachine"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.vms[identifier]; !ok {
		return client.ErrVirtualMachineNotFound
	}

	delete(c.vms, identifier)
	return nil
}

// StartVirtualMachine transitions the virtual machine to RunningStatus and
// emits a vm/state_changed WebSocket event.
func (c *Client) StartVirtualMachine(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "StartVirtualMachine"); err != nil {
		return err
	}

	return c.setVMStatus(identifier, types.RunningStatus)
}

// StopVirtualMachine transitions the virtual machine to StoppedStatus and emits
// a vm/state_changed WebSocket event.
func (c *Client) StopVirtualMachine(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "StopVirtualMachine"); err != nil {
		return err
	}

	return c.setVMStatus(identifier, types.StoppedStatus)
}

// KillVirtualMachine forcefully transitions the virtual machine to
// StoppedStatus and emits a vm/state_changed WebSocket event.
func (c *Client) KillVirtualMachine(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "KillVirtualMachine"); err != nil {
		return err
	}

	return c.setVMStatus(identifier, types.StoppedStatus)
}

func (c *Client) setVMStatus(identifier int64, status string) error {
	deliveries, err := func() ([]eventDelivery, error) {
		c.mu.Lock()
		defer c.mu.Unlock()

		vm, ok := c.vms[identifier]
		if !ok {
			return nil, client.ErrVirtualMachineNotFound
		}

		vm.Status = status
		c.vms[identifier] = vm

		d := c.prepareEventDeliveriesLocked(types.EventDescription{
			Source: types.EventSourceVM,
			Name:   types.EventStateChanged,
		}, types.VmStateChange{
			ID:     int(identifier),
			Status: status,
		})
		return d, nil
	}()
	if err != nil {
		return err
	}

	deliverEvents(deliveries)
	return nil
}
