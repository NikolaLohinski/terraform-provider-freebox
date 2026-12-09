package mock_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/mock"
)

func TestVirtualMachinesLifecyclePowerAndEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := mock.New()

	// Name length validation (> 30 chars).
	if _, err := c.CreateVirtualMachine(ctx, types.VirtualMachinePayload{
		Name: strings.Repeat("a", 31),
	}); !errors.Is(err, client.ErrVirtualMachineNameTooLong) {
		t.Fatalf("expected ErrVirtualMachineNameTooLong, got %v", err)
	}

	// Distributions.
	dists, err := c.GetVirtualMachineDistributions(ctx)
	if err != nil || len(dists) == 0 {
		t.Fatalf("expected default distributions, got %+v, %v", dists, err)
	}
	c.SeedVirtualMachineDistributions([]types.VirtualMachineDistribution{{Name: "Custom", OS: types.FedoraOS}})
	dists, err = c.GetVirtualMachineDistributions(ctx)
	if err != nil || len(dists) != 1 || dists[0].Name != "Custom" {
		t.Fatalf("seeded distributions mismatch: %+v, %v", dists, err)
	}

	// Create VM.
	vm, err := c.CreateVirtualMachine(ctx, types.VirtualMachinePayload{
		Name:   "test-vm",
		VCPUs:  2,
		Memory: 1024,
		OS:     types.DebianOS,
	})
	if err != nil {
		t.Fatalf("CreateVirtualMachine: %v", err)
	}
	if vm.ID == 0 || vm.Mac == "" || vm.Status != types.StoppedStatus {
		t.Fatalf("unexpected created VM: %+v", vm)
	}

	// Subscribe to VM state_changed events and an unrelated disk event stream.
	vmEvents, err := c.ListenEvents(ctx, []types.EventDescription{{
		Source: types.EventSourceVM,
		Name:   types.EventStateChanged,
	}})
	if err != nil {
		t.Fatalf("ListenEvents VM: %v", err)
	}
	diskEvents, err := c.ListenEvents(ctx, []types.EventDescription{{
		Source: types.EventSourceVMDisk,
		Name:   types.EventDiskTaskDone,
	}})
	if err != nil {
		t.Fatalf("ListenEvents disk: %v", err)
	}

	// Start -> running, live UsedCPUs/UsedMemory updates, event delivered.
	if err := c.StartVirtualMachine(ctx, vm.ID); err != nil {
		t.Fatalf("StartVirtualMachine: %v", err)
	}
	info, err := c.GetVirtualMachineInfo(ctx)
	if err != nil || info.UsedCPUs != 2 || info.UsedMemory != 1024 {
		t.Fatalf("expected UsedCPUs=2, UsedMemory=1024, got %+v, %v", info, err)
	}

	select {
	case ev := <-vmEvents:
		change, err := ev.Notification.VmStateChange()
		if err != nil || change.ID != int(vm.ID) || change.Status != types.RunningStatus {
			t.Fatalf("unexpected VmStateChange event: %+v, %v", change, err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for start event")
	}

	// Unrelated subscriber should not receive the VM state event.
	select {
	case ev := <-diskEvents:
		t.Fatalf("unexpected event on unrelated disk subscriber: %+v", ev)
	default:
	}

	// Update preserves ID, Mac, Status.
	updated, err := c.UpdateVirtualMachine(ctx, vm.ID, types.VirtualMachinePayload{
		Name:   "renamed-vm",
		VCPUs:  1,
		Memory: 512,
	})
	if err != nil || updated.Name != "renamed-vm" || updated.Mac != vm.Mac || updated.Status != types.RunningStatus {
		t.Fatalf("UpdateVirtualMachine mismatch: %+v, %v", updated, err)
	}

	// Stop & Kill transition to StoppedStatus and emit events.
	if err := c.StopVirtualMachine(ctx, vm.ID); err != nil {
		t.Fatalf("StopVirtualMachine: %v", err)
	}
	select {
	case ev := <-vmEvents:
		change, err := ev.Notification.VmStateChange()
		if err != nil || change.Status != types.StoppedStatus {
			t.Fatalf("expected stopped event, got %+v, %v", change, err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for stop event")
	}

	if err := c.KillVirtualMachine(ctx, vm.ID); err != nil {
		t.Fatalf("KillVirtualMachine: %v", err)
	}
	select {
	case ev := <-vmEvents:
		change, err := ev.Notification.VmStateChange()
		if err != nil || change.Status != types.StoppedStatus {
			t.Fatalf("expected stopped event after kill, got %+v, %v", change, err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for kill event")
	}

	// Delete and verify ErrVirtualMachineNotFound.
	if err := c.DeleteVirtualMachine(ctx, vm.ID); err != nil {
		t.Fatalf("DeleteVirtualMachine: %v", err)
	}
	if _, err := c.GetVirtualMachine(ctx, vm.ID); !errors.Is(err, client.ErrVirtualMachineNotFound) {
		t.Fatalf("expected ErrVirtualMachineNotFound, got %v", err)
	}
	if err := c.StartVirtualMachine(ctx, vm.ID); !errors.Is(err, client.ErrVirtualMachineNotFound) {
		t.Fatalf("expected ErrVirtualMachineNotFound on Start, got %v", err)
	}

	// Context cancellation closes subscriber channels safely and subsequent emits do not panic.
	cancel()
	select {
	case _, open := <-vmEvents:
		if open {
			t.Fatal("expected vmEvents channel to close after cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for vmEvents channel to close")
	}
	if err := c.EmitEvent(types.EventDescription{
		Source: types.EventSourceVM,
		Name:   types.EventStateChanged,
	}, types.VmStateChange{ID: 1, Status: types.StoppedStatus}); err != nil {
		t.Fatalf("EmitEvent after cancel: %v", err)
	}
}

func TestVirtualDisksLifecycleResizeAndErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := mock.New()

	// Missing disk returns dual error matching ErrPathNotFound AND APIError{Code: DiskErrorNotFound}.
	_, err := c.GetVirtualDiskInfo(ctx, "/Freebox/VMs/missing.qcow2")
	if !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected errors.Is(err, ErrPathNotFound), got %v", err)
	}
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != types.DiskErrorNotFound {
		t.Fatalf("expected APIError{Code: %q}, got %v", types.DiskErrorNotFound, err)
	}

	// Negative size rejected.
	if _, err := c.CreateVirtualDisk(ctx, types.VirtualDisksCreatePayload{
		DiskPath: types.Base64Path("/Freebox/VMs/bad.qcow2"),
		Size:     -1,
		DiskType: types.QCow2Disk,
	}); !errors.Is(err, client.ErrVMDiskSizeInvalid) {
		t.Fatalf("expected ErrVMDiskSizeInvalid on create, got %v", err)
	}

	diskEvents, err := c.ListenEvents(ctx, []types.EventDescription{{
		Source: types.EventSourceVMDisk,
		Name:   types.EventDiskTaskDone,
	}})
	if err != nil {
		t.Fatalf("ListenEvents: %v", err)
	}

	// Create virtual disk emits disk_task_done and creates completed task.
	taskID, err := c.CreateVirtualDisk(ctx, types.VirtualDisksCreatePayload{
		DiskPath: types.Base64Path("/Freebox/VMs/root.qcow2"),
		Size:     10 * 1024 * 1024,
		DiskType: types.QCow2Disk,
	})
	if err != nil {
		t.Fatalf("CreateVirtualDisk: %v", err)
	}
	task, err := c.GetVirtualDiskTask(ctx, taskID)
	if err != nil || !task.Done || task.Error || task.Type != types.DiskTaskTypeCreate {
		t.Fatalf("unexpected create disk task: %+v, %v", task, err)
	}
	select {
	case ev := <-diskEvents:
		dt, err := ev.Notification.VmDiskTask()
		if err != nil || !dt.Done || dt.ID != int(taskID) {
			t.Fatalf("unexpected VmDiskTask event: %+v, %v", dt, err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for disk create event")
	}

	// Duplicate creation returns APIError{Code: DiskTaskErrorExists}.
	_, err = c.CreateVirtualDisk(ctx, types.VirtualDisksCreatePayload{
		DiskPath: types.Base64Path("/Freebox/VMs/root.qcow2"),
		Size:     10 * 1024 * 1024,
		DiskType: types.QCow2Disk,
	})
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.Code != string(types.DiskTaskErrorExists) {
		t.Fatalf("expected DiskTaskErrorExists, got %v", err)
	}

	// Resize adds +1024 bytes (matching Freebox API quirk compensated in resource_virtual_disk.go).
	const requestedNewSize = int64(20 * 1024 * 1024)
	resizeTaskID, err := c.ResizeVirtualDisk(ctx, types.VirtualDisksResizePayload{
		DiskPath:    types.Base64Path("/Freebox/VMs/root.qcow2"),
		NewSize:     requestedNewSize - 1_024,
		ShrinkAllow: true,
	})
	if err != nil {
		t.Fatalf("ResizeVirtualDisk: %v", err)
	}
	info, err := c.GetVirtualDiskInfo(ctx, "/Freebox/VMs/root.qcow2")
	if err != nil || info.VirtualSize != requestedNewSize {
		t.Fatalf("expected VirtualSize=%d after resize, got %+v, %v", requestedNewSize, info, err)
	}

	// Shrinking without ShrinkAllow fails with DiskTaskErrorTooSmall.
	_, err = c.ResizeVirtualDisk(ctx, types.VirtualDisksResizePayload{
		DiskPath:    types.Base64Path("/Freebox/VMs/root.qcow2"),
		NewSize:     1024,
		ShrinkAllow: false,
	})
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.Code != string(types.DiskTaskErrorTooSmall) {
		t.Fatalf("expected DiskTaskErrorTooSmall, got %v", err)
	}

	// Negative resize rejected; missing disk returns ErrPathNotFound.
	if _, err := c.ResizeVirtualDisk(ctx, types.VirtualDisksResizePayload{
		DiskPath: types.Base64Path("/Freebox/VMs/root.qcow2"),
		NewSize:  -5,
	}); !errors.Is(err, client.ErrVMDiskSizeInvalid) {
		t.Fatalf("expected ErrVMDiskSizeInvalid on resize, got %v", err)
	}
	if _, err := c.ResizeVirtualDisk(ctx, types.VirtualDisksResizePayload{
		DiskPath: types.Base64Path("/Freebox/VMs/nope.qcow2"),
		NewSize:  1024,
	}); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected ErrPathNotFound on missing disk resize, got %v", err)
	}

	// DeleteVirtualDiskTask & ErrTaskNotFound.
	if err := c.DeleteVirtualDiskTask(ctx, resizeTaskID); err != nil {
		t.Fatalf("DeleteVirtualDiskTask: %v", err)
	}
	if _, err := c.GetVirtualDiskTask(ctx, resizeTaskID); !errors.Is(err, client.ErrTaskNotFound) {
		t.Fatalf("expected ErrTaskNotFound after DeleteVirtualDiskTask, got %v", err)
	}
}

func TestEventSubscribersReceiveIsolatedPayloadSlices(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := mock.New()
	desc := types.EventDescription{
		Source: types.EventSourceVM,
		Name:   types.EventStateChanged,
	}

	sub1, err := c.ListenEvents(ctx, []types.EventDescription{desc})
	if err != nil {
		t.Fatalf("ListenEvents sub1: %v", err)
	}
	sub2, err := c.ListenEvents(ctx, []types.EventDescription{desc})
	if err != nil {
		t.Fatalf("ListenEvents sub2: %v", err)
	}

	original := `{"id":7,"status":"running"}`
	callerBuf := json.RawMessage([]byte(original))
	c.EmitRawEvent(desc, types.Event{
		Notification: types.WebSocketNotification{
			Action:  types.WebSocketAction(desc.String()),
			Success: true,
			Source:  desc.Source,
			Event:   desc.Name,
			Result:  callerBuf,
		},
	})
	// Mutating caller's slice after EmitRawEvent must not corrupt delivered events.
	callerBuf[0] = 'X'

	recv := func(ch <-chan types.Event, label string) types.Event {
		t.Helper()
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("%s channel closed unexpectedly", label)
			}
			return ev
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for event on %s", label)
			return types.Event{}
		}
	}

	ev1 := recv(sub1, "sub1 (EmitRawEvent)")
	if string(ev1.Notification.Result) != original {
		t.Fatalf("sub1 saw caller mutation: got %q, want %q", string(ev1.Notification.Result), original)
	}
	// Mutating sub1's slice must not affect sub2's delivered event.
	ev1.Notification.Result[0] = 'Y'

	ev2 := recv(sub2, "sub2 (EmitRawEvent)")
	if string(ev2.Notification.Result) != original {
		t.Fatalf("sub2 saw sub1 mutation: got %q, want %q", string(ev2.Notification.Result), original)
	}

	// Verify EmitEvent also delivers isolated slices to each subscriber.
	if err := c.EmitEvent(desc, types.VmStateChange{ID: 9, Status: types.StoppedStatus}); err != nil {
		t.Fatalf("EmitEvent: %v", err)
	}
	emitted1 := recv(sub1, "sub1 (EmitEvent)")
	emitted1.Notification.Result[0] = 'Z'
	emitted2 := recv(sub2, "sub2 (EmitEvent)")
	change, err := emitted2.Notification.VmStateChange()
	if err != nil || change.ID != 9 || change.Status != types.StoppedStatus {
		t.Fatalf("sub2 failed to decode isolated EmitEvent payload: %+v, %v", change, err)
	}
}

func TestOverwriteVirtualDiskWithNormalFileInvalidatesMetadata(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	diskPath := "/Freebox/VMs/replaced.qcow2"
	if _, err := c.CreateVirtualDisk(ctx, types.VirtualDisksCreatePayload{
		DiskPath: types.Base64Path(diskPath),
		Size:     4 * 1024 * 1024,
		DiskType: types.QCow2Disk,
	}); err != nil {
		t.Fatalf("CreateVirtualDisk: %v", err)
	}
	if _, err := c.GetVirtualDiskInfo(ctx, diskPath); err != nil {
		t.Fatalf("expected virtual disk info before overwrite: %v", err)
	}

	// Overwrite via upload must invalidate virtual disk metadata while preserving the new file.
	content := []byte("plain-text-upload")
	w, _, err := c.FileUploadStart(ctx, types.FileUploadStartActionInput{
		Size:     len(content),
		Dirname:  types.Base64Path("/Freebox/VMs"),
		Filename: "replaced.qcow2",
		Force:    types.FileUploadStartActionForceOverwrite,
	})
	if err != nil {
		t.Fatalf("FileUploadStart: %v", err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatalf("upload Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("upload Close: %v", err)
	}
	if info, err := c.GetFileInfo(ctx, diskPath); err != nil || info.SizeBytes != uint64(len(content)) {
		t.Fatalf("expected overwritten normal file, got %+v, %v", info, err)
	}
	if _, err := c.GetVirtualDiskInfo(ctx, diskPath); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected stale virtual disk metadata to be invalidated after upload, got %v", err)
	}

	// Overwrite via download must also invalidate virtual disk metadata.
	c.SeedVirtualDisk(diskPath, types.VirtualDiskInfo{Type: types.QCow2Disk, VirtualSize: 4096})
	if _, err := c.AddDownloadTask(ctx, types.DownloadRequest{
		DownloadURLs:      []string{"https://example.test/not-a-disk.txt"},
		DownloadDirectory: "/Freebox/VMs",
		Filename:          "replaced.qcow2",
	}); err != nil {
		t.Fatalf("AddDownloadTask: %v", err)
	}
	if _, err := c.GetVirtualDiskInfo(ctx, diskPath); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected stale virtual disk metadata to be invalidated after download, got %v", err)
	}

	// Overwrite via SeedFile must also invalidate virtual disk metadata.
	c.SeedVirtualDisk(diskPath, types.VirtualDiskInfo{Type: types.QCow2Disk, VirtualSize: 4096})
	c.SeedFile(diskPath, []byte("normal"), "text/plain")
	if _, err := c.GetVirtualDiskInfo(ctx, diskPath); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected stale virtual disk metadata to be invalidated after SeedFile, got %v", err)
	}
}
