package mock

import (
	"context"
	"fmt"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

const freeboxResizeOverheadBytes = 1_024

func virtualDiskNotFoundErr() error {
	return fmt.Errorf("%w: %w", client.ErrPathNotFound, &client.APIError{
		Code:    types.DiskErrorNotFound,
		Message: "file not found",
	})
}

// GetVirtualDiskInfo returns metadata for the virtual disk at path. When the
// disk does not exist, the returned error matches both client.ErrPathNotFound
// and *client.APIError with Code == types.DiskErrorNotFound.
func (c *Client) GetVirtualDiskInfo(ctx context.Context, p string) (types.VirtualDiskInfo, error) {
	if err := c.checkError(ctx, "GetVirtualDiskInfo"); err != nil {
		return types.VirtualDiskInfo{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	key := normalizeFSKey(p)
	disk, ok := c.virtualDisks[key]
	if !ok {
		return types.VirtualDiskInfo{}, virtualDiskNotFoundErr()
	}

	return disk, nil
}

// GetVirtualDiskTask returns the virtual disk task for identifier, or
// client.ErrTaskNotFound if it does not exist.
func (c *Client) GetVirtualDiskTask(ctx context.Context, identifier int64) (types.VirtualMachineDiskTask, error) {
	if err := c.checkError(ctx, "GetVirtualDiskTask"); err != nil {
		return types.VirtualMachineDiskTask{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	task, ok := c.virtualDiskTasks[identifier]
	if !ok {
		return types.VirtualMachineDiskTask{}, client.ErrTaskNotFound
	}

	return task, nil
}

// CreateVirtualDisk creates a new virtual disk file and metadata entry, records
// a completed VirtualMachineDiskTask, and emits a vm/disk_task_done event.
func (c *Client) CreateVirtualDisk(ctx context.Context, payload types.VirtualDisksCreatePayload) (int64, error) {
	if err := c.checkError(ctx, "CreateVirtualDisk"); err != nil {
		return 0, err
	}

	if payload.Size < 0 {
		return 0, client.ErrVMDiskSizeInvalid
	}

	taskID, deliveries, err := func() (int64, []eventDelivery, error) {
		c.mu.Lock()
		defer c.mu.Unlock()

		key := normalizeFSKey(string(payload.DiskPath))
		if key == "" {
			return 0, nil, &client.APIError{
				Code:    string(types.DiskTaskErrorInternal),
				Message: "empty disk path",
			}
		}

		if _, exists := c.fsEntries[key]; exists {
			return 0, nil, &client.APIError{
				Code:    string(types.DiskTaskErrorExists),
				Message: "disk already exists",
			}
		}
		if _, exists := c.virtualDisks[key]; exists {
			return 0, nil, &client.APIError{
				Code:    string(types.DiskTaskErrorExists),
				Message: "disk already exists",
			}
		}

		diskType := payload.DiskType
		if diskType == "" {
			diskType = types.QCow2Disk
		}

		var actualSize int64
		if diskType == types.RawDisk {
			actualSize = payload.Size
		} else {
			actualSize = 196_608 // Minimal qcow2 header allocation.
		}

		if err := c.writeFileLocked(key, []byte("mock-virtual-disk"), "application/octet-stream"); err != nil {
			return 0, nil, err
		}
		c.virtualDisks[key] = types.VirtualDiskInfo{
			Type:        diskType,
			ActualSize:  actualSize,
			VirtualSize: payload.Size,
		}

		c.nextDiskTaskID++
		id := c.nextDiskTaskID
		c.virtualDiskTasks[id] = types.VirtualMachineDiskTask{
			ID:    id,
			Type:  types.DiskTaskTypeCreate,
			Done:  true,
			Error: false,
		}

		d := c.prepareEventDeliveriesLocked(types.EventDescription{
			Source: types.EventSourceVMDisk,
			Name:   types.EventDiskTaskDone,
		}, types.VmDiskTask{
			ID:   int(id),
			Type: types.DiskTaskTypeCreate,
			Done: true,
		})
		return id, d, nil
	}()
	if err != nil {
		return 0, err
	}

	deliverEvents(deliveries)
	return taskID, nil
}

// ResizeVirtualDisk resizes an existing virtual disk, adding the 1KB overhead
// exhibited by the Freebox API (VirtualSize = payload.NewSize + 1024), records
// a completed VirtualMachineDiskTask, and emits a vm/disk_task_done event.
func (c *Client) ResizeVirtualDisk(ctx context.Context, payload types.VirtualDisksResizePayload) (int64, error) {
	if err := c.checkError(ctx, "ResizeVirtualDisk"); err != nil {
		return 0, err
	}

	if payload.NewSize < 0 {
		return 0, client.ErrVMDiskSizeInvalid
	}

	taskID, deliveries, err := func() (int64, []eventDelivery, error) {
		c.mu.Lock()
		defer c.mu.Unlock()

		key := normalizeFSKey(string(payload.DiskPath))
		disk, ok := c.virtualDisks[key]
		if !ok {
			return 0, nil, client.ErrPathNotFound
		}

		newVirtualSize := payload.NewSize + freeboxResizeOverheadBytes
		if !payload.ShrinkAllow && newVirtualSize < disk.VirtualSize {
			return 0, nil, &client.APIError{
				Code:    string(types.DiskTaskErrorTooSmall),
				Message: "shrinking disk requires shrink_allow",
			}
		}

		disk.VirtualSize = newVirtualSize
		if disk.Type == types.RawDisk {
			disk.ActualSize = newVirtualSize
		}
		c.virtualDisks[key] = disk

		c.nextDiskTaskID++
		id := c.nextDiskTaskID
		c.virtualDiskTasks[id] = types.VirtualMachineDiskTask{
			ID:    id,
			Type:  types.DiskTaskTypeResize,
			Done:  true,
			Error: false,
		}

		d := c.prepareEventDeliveriesLocked(types.EventDescription{
			Source: types.EventSourceVMDisk,
			Name:   types.EventDiskTaskDone,
		}, types.VmDiskTask{
			ID:   int(id),
			Type: types.DiskTaskTypeResize,
			Done: true,
		})
		return id, d, nil
	}()
	if err != nil {
		return 0, err
	}

	deliverEvents(deliveries)
	return taskID, nil
}

// DeleteVirtualDiskTask removes a virtual disk task, or returns
// client.ErrTaskNotFound if it does not exist.
func (c *Client) DeleteVirtualDiskTask(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "DeleteVirtualDiskTask"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.virtualDiskTasks[identifier]; !ok {
		return client.ErrTaskNotFound
	}

	delete(c.virtualDiskTasks, identifier)
	return nil
}
