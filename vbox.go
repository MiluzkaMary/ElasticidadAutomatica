package main

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const BaseSnapshotName = "base-snapshot"

type diskAttachment struct {
	VMName     string
	StorageCtl string
	Port       int
	Device     int
}

func VBoxCloneBalancer(vmName string) error {
	fmt.Printf("[VBOX] Cloning balancer VM from VMBase -> %s\n", vmName)
	output, err := RunVBoxCommand("clonevm", "VMBase", "--name", vmName, "--register", "--options", "keepallmacs")
	fmt.Printf("[VBOX] clonevm output for %s:\n%s\n", vmName, output)
	if err != nil {
		return fmt.Errorf("failed to clone balancer %s: %w", vmName, err)
	}

	fmt.Printf("[VBOX] Setting disk as multiattach for %s\n", vmName)
	if err := VBoxSetDiskMultiattach(vmName); err != nil {
		return err
	}

	fmt.Printf("[VBOX] Balancer clone completed: %s\n", vmName)
	return nil
}

func VBoxSetDiskMultiattach(vmName string) error {
	vdiPath, err := findPrimaryVDIPathForVM(vmName)
	if err != nil {
		return err
	}
	fmt.Printf("[VBOX] Setting disk multiattach: %s\n", vdiPath)

	attachments, err := findVDIAttachments(vdiPath)
	if err != nil {
		return err
	}

	if err := detachAttachments(attachments); err != nil {
		return err
	}

	output, err := RunVBoxCommand("modifyhd", vdiPath, "--type", "multiattach")
	fmt.Printf("[VBOX] modifyhd output for %s:\n%s\n", vmName, output)
	if err != nil {
		return fmt.Errorf("failed to set multiattach for %s: %w", vmName, err)
	}

	if err := reattachDisk(vdiPath, attachments); err != nil {
		return err
	}

	fmt.Printf("[VBOX] Disk configured as multiattach for %s\n", vmName)
	return nil
}

func VBoxCloneServer(balancerVMName, serverVMName string) error {
	fmt.Printf("[VBOX] Cloning server VM from %s -> %s\n", balancerVMName, serverVMName)
	output, err := RunVBoxCommand("clonevm", balancerVMName, "--snapshot", BaseSnapshotName, "--name", serverVMName, "--register", "--options", "link")
	fmt.Printf("[VBOX] clonevm output for %s:\n%s\n", serverVMName, output)
	if err != nil {
		return fmt.Errorf("failed to clone server %s from %s: %w", serverVMName, balancerVMName, err)
	}

	fmt.Printf("[VBOX] Server clone completed: %s\n", serverVMName)
	return nil
}

func VBoxStartVM(vmName string) error {
	fmt.Printf("[VBOX] Starting VM %s in headless mode\n", vmName)
	output, err := RunVBoxCommand("startvm", vmName, "--type", "headless")
	fmt.Printf("[VBOX] startvm output for %s:\n%s\n", vmName, output)
	if err != nil {
		return fmt.Errorf("failed to start VM %s: %w", vmName, err)
	}

	fmt.Printf("[VBOX] VM started: %s\n", vmName)
	return nil
}

func VBoxPowerOff(vmName string) error {
	fmt.Printf("[VBOX] Powering off VM %s\n", vmName)
	output, err := RunVBoxCommand("controlvm", vmName, "poweroff")
	fmt.Printf("[VBOX] poweroff output for %s:\n%s\n", vmName, output)
	if err != nil {
		return fmt.Errorf("failed to power off VM %s: %w", vmName, err)
	}

	fmt.Printf("[VBOX] Waiting 3 seconds after poweroff for %s\n", vmName)
	time.Sleep(3 * time.Second)
	return nil
}

func VBoxDeleteVM(vmName string) error {
	fmt.Printf("[VBOX] Deleting VM %s\n", vmName)
	output, err := RunVBoxCommand("unregistervm", vmName, "--delete")
	fmt.Printf("[VBOX] unregistervm output for %s:\n%s\n", vmName, output)
	if err != nil {
		return fmt.Errorf("failed to delete VM %s: %w", vmName, err)
	}

	fmt.Printf("[VBOX] VM deleted: %s\n", vmName)
	return nil
}

func VBoxTakeSnapshot(vmName, snapshotName string) error {
	fmt.Printf("[VBOX] Taking snapshot %s on VM %s\n", snapshotName, vmName)
	output, err := RunVBoxCommandWithTimeout(120, "snapshot", vmName, "take", snapshotName, "--pause")
	fmt.Printf("[VBOX] snapshot take output for %s/%s:\n%s\n", vmName, snapshotName, output)
	if err != nil {
		msg := strings.ToLower(err.Error() + " " + output)
		if strings.Contains(msg, "already exists") {
			fmt.Printf("[VBOX] Snapshot %s already exists on %s, continuing\n", snapshotName, vmName)
			return nil
		}
		return fmt.Errorf("failed to take snapshot %s on %s: %w", snapshotName, vmName, err)
	}

	fmt.Printf("[VBOX] Snapshot created: %s on %s\n", snapshotName, vmName)
	return nil
}

func VBoxDeleteSnapshot(vmName, snapshotName string) error {
	fmt.Printf("[VBOX] Deleting snapshot %s on VM %s\n", snapshotName, vmName)
	output, err := RunVBoxCommandWithTimeout(120, "snapshot", vmName, "delete", snapshotName)
	fmt.Printf("[VBOX] snapshot delete output for %s/%s:\n%s\n", vmName, snapshotName, output)
	if err != nil {
		msg := strings.ToLower(err.Error() + " " + output)
		if strings.Contains(msg, "could not find a snapshot") || strings.Contains(msg, "does not exist") || strings.Contains(msg, "not found") {
			fmt.Printf("[VBOX] Snapshot %s not found on %s, continuing\n", snapshotName, vmName)
			return nil
		}
		return fmt.Errorf("failed to delete snapshot %s on %s: %w", snapshotName, vmName, err)
	}

	fmt.Printf("[VBOX] Snapshot deleted: %s on %s\n", snapshotName, vmName)
	return nil
}

func VBoxClearIPCache(vmName string) {
	fmt.Printf("[VBOX] Clearing IP guestproperty cache for %s\n", vmName)
	output, err := RunVBoxCommand("guestproperty", "delete", vmName, "/VirtualBox/GuestInfo/Net/0/V4/IP")
	fmt.Printf("[VBOX] guestproperty delete output for %s:\n%s\n", vmName, output)
	if err != nil {
		fmt.Printf("[VBOX] Warning: failed clearing IP cache for %s: %v\n", vmName, err)
		return
	}

	fmt.Printf("[VBOX] IP guestproperty cache cleared for %s\n", vmName)
}

func RunVBoxCommand(args ...string) (string, error) {
	return RunVBoxCommandWithTimeout(300, args...)
}

func RunVBoxCommandWithTimeout(timeoutSeconds int, args ...string) (string, error) {
	fmt.Printf("[VBOX] Running command: VBoxManage %s\n", strings.Join(args, " "))

	if timeoutSeconds <= 0 {
		timeoutSeconds = 300
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSeconds)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "VBoxManage", args...)
	outputBytes, err := cmd.CombinedOutput()
	output := string(outputBytes)

	if ctx.Err() == context.DeadlineExceeded {
		return output, fmt.Errorf("VBoxManage command timed out after %d seconds: %s", timeoutSeconds, strings.Join(args, " "))
	}
	if err != nil {
		return output, fmt.Errorf("VBoxManage command failed: %w", err)
	}

	return output, nil
}

func findPrimaryVDIPathForVM(vmName string) (string, error) {
	output, err := RunVBoxCommand("showvminfo", vmName, "--machinereadable")
	if err != nil {
		return "", fmt.Errorf("failed getting VM info for %s: %w", vmName, err)
	}

	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		key := strings.Trim(parts[0], "\"")
		if !isStorageAttachmentKey(key) {
			continue
		}

		value, ok := unquoteVBoxValue(parts[1])
		if !ok {
			continue
		}
		if strings.HasSuffix(strings.ToLower(value), ".vdi") {
			return value, nil
		}
	}

	return "", fmt.Errorf("no attached VDI found for VM %s", vmName)
}

func findVDIAttachments(vdiPath string) ([]diskAttachment, error) {
	vmNames, err := listVMNames()
	if err != nil {
		return nil, err
	}

	normalizedTarget := strings.ToLower(strings.ReplaceAll(vdiPath, `\\`, `/`))
	attachments := make([]diskAttachment, 0)

	for _, vmName := range vmNames {
		output, err := RunVBoxCommand("showvminfo", vmName, "--machinereadable")
		if err != nil {
			return nil, fmt.Errorf("failed getting VM info for %s: %w", vmName, err)
		}

		for _, line := range strings.Split(output, "\n") {
			if !strings.Contains(line, "=") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			key := strings.Trim(parts[0], "\"")
			if !isStorageAttachmentKey(key) {
				continue
			}

			value, ok := unquoteVBoxValue(parts[1])
			if !ok {
				continue
			}
			normalizedValue := strings.ToLower(strings.ReplaceAll(value, `\\`, `/`))
			if normalizedValue != normalizedTarget {
				continue
			}

			storageCtl, port, device, parseErr := parseStorageAttachmentKey(key)
			if parseErr != nil {
				return nil, parseErr
			}

			attachments = append(attachments, diskAttachment{
				VMName:     vmName,
				StorageCtl: storageCtl,
				Port:       port,
				Device:     device,
			})
		}
	}

	if len(attachments) == 0 {
		return nil, fmt.Errorf("no VM attachments found for disk %s", vdiPath)
	}

	return attachments, nil
}

func detachAttachments(attachments []diskAttachment) error {
	for _, a := range attachments {
		fmt.Printf("[VBOX] Detaching disk from %s (%s port=%d device=%d)\n", a.VMName, a.StorageCtl, a.Port, a.Device)
		if _, err := RunVBoxCommand(
			"storageattach", a.VMName,
			"--storagectl", a.StorageCtl,
			"--port", strconv.Itoa(a.Port),
			"--device", strconv.Itoa(a.Device),
			"--medium", "none",
		); err != nil {
			return fmt.Errorf("failed detaching disk from %s: %w", a.VMName, err)
		}
	}
	return nil
}

func reattachDisk(vdiPath string, attachments []diskAttachment) error {
	for _, a := range attachments {
		fmt.Printf("[VBOX] Reattaching disk to %s (%s port=%d device=%d)\n", a.VMName, a.StorageCtl, a.Port, a.Device)
		if _, err := RunVBoxCommand(
			"storageattach", a.VMName,
			"--storagectl", a.StorageCtl,
			"--port", strconv.Itoa(a.Port),
			"--device", strconv.Itoa(a.Device),
			"--type", "hdd",
			"--medium", vdiPath,
		); err != nil {
			return fmt.Errorf("failed reattaching disk to %s: %w", a.VMName, err)
		}
	}
	return nil
}

func listVMNames() ([]string, error) {
	output, err := RunVBoxCommand("list", "vms")
	if err != nil {
		return nil, fmt.Errorf("failed listing VMs: %w", err)
	}

	vms := make([]string, 0)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		start := strings.Index(line, `"`)
		if start == -1 {
			continue
		}
		end := strings.Index(line[start+1:], `"`)
		if end == -1 {
			continue
		}
		vmName := line[start+1 : start+1+end]
		if vmName != "" {
			vms = append(vms, vmName)
		}
	}

	return vms, nil
}

func isStorageAttachmentKey(key string) bool {
	parts := strings.Split(key, "-")
	if len(parts) < 3 {
		return false
	}
	_, errPort := strconv.Atoi(parts[len(parts)-2])
	_, errDevice := strconv.Atoi(parts[len(parts)-1])
	return errPort == nil && errDevice == nil
}

func parseStorageAttachmentKey(key string) (string, int, int, error) {
	parts := strings.Split(key, "-")
	if len(parts) < 3 {
		return "", 0, 0, fmt.Errorf("invalid storage attachment key: %s", key)
	}

	port, err := strconv.Atoi(parts[len(parts)-2])
	if err != nil {
		return "", 0, 0, fmt.Errorf("invalid port in storage key %s: %w", key, err)
	}
	device, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return "", 0, 0, fmt.Errorf("invalid device in storage key %s: %w", key, err)
	}

	storageCtl := strings.Join(parts[:len(parts)-2], "-")
	storageCtl = strings.TrimSpace(storageCtl)
	if storageCtl == "" {
		return "", 0, 0, fmt.Errorf("empty storage controller in key: %s", key)
	}

	return storageCtl, port, device, nil
}

func unquoteVBoxValue(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if len(raw) >= 2 && strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		unquoted, err := strconv.Unquote(raw)
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(unquoted), true
	}
	return strings.TrimSpace(raw), true
}
