package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	initialBootstrapIPTimeoutSeconds = 240
	postRebootIPTimeoutSeconds       = 240
	sshWaitTimeoutSeconds            = 420
)

func CreateBalancerVM(lb *LoadBalancer) error {
	if lb == nil {
		return errors.New("load balancer is nil")
	}

	defer func() {
		if r := recover(); r != nil {
			setLoadBalancerStatus(lb, StatusError)
			LogError(fmt.Sprintf("panic creando balanceador %s: %v", lb.Name, r))
		}
	}()

	cloneMu.Lock()
	err := setLoadBalancerStatus(lb, StatusCloning)
	if err == nil {
		err = VBoxCloneBalancer(lb.VMName)
	}
	cloneMu.Unlock()
	if err != nil {
		return failLoadBalancer(lb, err, "error clonando balanceador")
	}

	if err := setLoadBalancerStatus(lb, StatusStarting); err != nil {
		return failLoadBalancer(lb, err, "error actualizando estado STARTING")
	}
	if err := VBoxStartVM(lb.VMName); err != nil {
		return failLoadBalancer(lb, err, "error iniciando VM balanceador")
	}

	// Clear stale guestproperty values from previous clones before first IP lookup.
	VBoxClearIPCache(lb.VMName)

	if err := setLoadBalancerStatus(lb, StatusWaitingSSH); err != nil {
		return failLoadBalancer(lb, err, "error actualizando estado WAITING_SSH")
	}
	bootstrapIP, err := waitForBootstrapIP(lb.VMName, initialBootstrapIPTimeoutSeconds)
	if err != nil {
		return failLoadBalancer(lb, err, "error obteniendo IP temporal")
	}
	client, err := WaitForSSH(bootstrapIP, sshWaitTimeoutSeconds)
	if err != nil {
		return failLoadBalancer(lb, err, "error esperando SSH inicial")
	}

	if err := setLoadBalancerStatus(lb, StatusConfiguringHostname); err != nil {
		_ = client.Close()
		return failLoadBalancer(lb, err, "error actualizando estado CONFIGURING_HOSTNAME")
	}
	if _, err := RunSSHCommand(client, "hostnamectl set-hostname "+shellEscapeArg(lb.Name)); err != nil {
		_ = client.Close()
		return failLoadBalancer(lb, err, "error configurando hostname")
	}
	hostsCmd := "sed -i 's/^127\\.0\\.1\\.1.*/127.0.1.1\\t" + shellEscapeSed(lb.Name) + "/' /etc/hosts"
	if _, err := RunSSHCommand(client, hostsCmd); err != nil {
		_ = client.Close()
		return failLoadBalancer(lb, err, "error actualizando /etc/hosts")
	}

	VBoxClearIPCache(lb.VMName)

	if err := setLoadBalancerStatus(lb, StatusRebooting); err != nil {
		_ = client.Close()
		return failLoadBalancer(lb, err, "error actualizando estado REBOOTING")
	}
	if _, err := RunSSHCommand(client, "reboot"); err != nil {
		if !isExpectedRebootDisconnect(err) {
			_ = client.Close()
			return failLoadBalancer(lb, err, "error ejecutando reboot")
		}
	}
	_ = client.Close()

	if err := setLoadBalancerStatus(lb, StatusWaitingReboot); err != nil {
		return failLoadBalancer(lb, err, "error actualizando estado WAITING_REBOOT")
	}
	postRebootIP, err := waitForBootstrapIP(lb.VMName, postRebootIPTimeoutSeconds)
	if err != nil {
		return failLoadBalancer(lb, err, "error obteniendo IP post-reboot")
	}
	client, err = WaitForSSH(postRebootIP, sshWaitTimeoutSeconds)
	if err != nil {
		return failLoadBalancer(lb, err, "error esperando SSH post-reboot")
	}
	defer client.Close()

	ipOutput, err := RunSSHCommand(client, "hostname -I | awk '{print $1}'")
	if err != nil {
		return failLoadBalancer(lb, err, "error obteniendo IP definitiva")
	}
	realIP := strings.TrimSpace(ipOutput)
	if realIP == "" {
		return failLoadBalancer(lb, errors.New("hostname -I devolvio vacio"), "error obteniendo IP definitiva")
	}

	configMu.Lock()
	lb.IP = realIP
	configMu.Unlock()
	ForgetHostKeyForIP(realIP)
	if err := SaveConfig(configPath); err != nil {
		return failLoadBalancer(lb, err, "error guardando IP definitiva")
	}
	LogInfo(fmt.Sprintf("%s IP definitiva: %s", lb.Name, lb.IP))

	if err := setLoadBalancerStatus(lb, StatusConfiguringService); err != nil {
		return failLoadBalancer(lb, err, "error actualizando estado CONFIGURING_SERVICE")
	}
	if err := EnsureHAProxyInstalled(client); err != nil {
		return failLoadBalancer(lb, err, "error instalando/configurando HAProxy")
	}
	if err := WriteBaseHAProxyConfig(client); err != nil {
		return failLoadBalancer(lb, err, "error escribiendo haproxy.cfg base")
	}
	_ = client.Close()

	if err := VBoxPowerOff(lb.VMName); err != nil {
		return failLoadBalancer(lb, err, "error apagando balanceador para snapshot base")
	}
	time.Sleep(5 * time.Second)

	if err := VBoxTakeSnapshot(lb.VMName, BaseSnapshotName); err != nil {
		return failLoadBalancer(lb, err, "error creando snapshot base del balanceador")
	}

	if err := VBoxStartVM(lb.VMName); err != nil {
		return failLoadBalancer(lb, err, "error iniciando balanceador post-snapshot")
	}

	VBoxClearIPCache(lb.VMName)
	postSnapshotIP, err := waitForBootstrapIP(lb.VMName, postRebootIPTimeoutSeconds)
	if err != nil {
		return failLoadBalancer(lb, err, "error obteniendo IP post-snapshot")
	}
	client, err = WaitForSSH(postSnapshotIP, 120)
	if err != nil {
		return failLoadBalancer(lb, err, "error verificando SSH del balanceador post-snapshot")
	}

	ipOutput, err = RunSSHCommand(client, "hostname -I | awk '{print $1}'")
	if err != nil {
		_ = client.Close()
		return failLoadBalancer(lb, err, "error obteniendo IP final post-snapshot")
	}
	_ = client.Close()

	realIP = strings.TrimSpace(ipOutput)
	if realIP == "" {
		return failLoadBalancer(lb, errors.New("hostname -I devolvio vacio post-snapshot"), "error obteniendo IP final")
	}

	configMu.Lock()
	lb.IP = realIP
	configMu.Unlock()
	ForgetHostKeyForIP(realIP)
	if err := SaveConfig(configPath); err != nil {
		return failLoadBalancer(lb, err, "error guardando IP final post-snapshot")
	}
	LogInfo(fmt.Sprintf("%s IP final post-snapshot: %s", lb.Name, lb.IP))

	if err := setLoadBalancerStatus(lb, StatusReady); err != nil {
		return failLoadBalancer(lb, err, "error actualizando estado READY")
	}
	LogInfo(lb.Name + " listo")
	return nil
}

func CreateServerVM(srv *Server, lb *LoadBalancer) error {
	if srv == nil {
		return errors.New("server is nil")
	}
	if lb == nil {
		return errors.New("load balancer is nil")
	}

	defer func() {
		if r := recover(); r != nil {
			setServerStatus(srv, StatusError)
			LogError(fmt.Sprintf("panic creando servidor %s: %v", srv.Name, r))
		}
	}()

	cloneMu.Lock()
	err := setServerStatus(srv, StatusCloning)
	if err == nil {
		err = VBoxCloneServer(lb.VMName, srv.VMName)
	}
	cloneMu.Unlock()
	if err != nil {
		return failServer(srv, err, "error clonando servidor")
	}

	if err := setServerStatus(srv, StatusStarting); err != nil {
		return failServer(srv, err, "error actualizando estado STARTING")
	}
	if err := VBoxStartVM(srv.VMName); err != nil {
		return failServer(srv, err, "error iniciando VM servidor")
	}

	// Clear stale guestproperty values from previous clones before first IP lookup.
	VBoxClearIPCache(srv.VMName)

	if err := setServerStatus(srv, StatusWaitingSSH); err != nil {
		return failServer(srv, err, "error actualizando estado WAITING_SSH")
	}
	bootstrapIP, err := waitForBootstrapIP(srv.VMName, initialBootstrapIPTimeoutSeconds)
	if err != nil {
		return failServer(srv, err, "error obteniendo IP temporal")
	}
	client, err := WaitForSSH(bootstrapIP, sshWaitTimeoutSeconds)
	if err != nil {
		return failServer(srv, err, "error esperando SSH inicial")
	}

	if err := setServerStatus(srv, StatusConfiguringHostname); err != nil {
		_ = client.Close()
		return failServer(srv, err, "error actualizando estado CONFIGURING_HOSTNAME")
	}
	if _, err := RunSSHCommand(client, "hostnamectl set-hostname "+shellEscapeArg(srv.Name)); err != nil {
		_ = client.Close()
		return failServer(srv, err, "error configurando hostname")
	}
	hostsCmd := "sed -i 's/^127\\.0\\.1\\.1.*/127.0.1.1\\t" + shellEscapeSed(srv.Name) + "/' /etc/hosts"
	if _, err := RunSSHCommand(client, hostsCmd); err != nil {
		_ = client.Close()
		return failServer(srv, err, "error actualizando /etc/hosts")
	}

	VBoxClearIPCache(srv.VMName)

	if err := setServerStatus(srv, StatusRebooting); err != nil {
		_ = client.Close()
		return failServer(srv, err, "error actualizando estado REBOOTING")
	}
	if _, err := RunSSHCommand(client, "reboot"); err != nil {
		if !isExpectedRebootDisconnect(err) {
			_ = client.Close()
			return failServer(srv, err, "error ejecutando reboot")
		}
	}
	_ = client.Close()

	if err := setServerStatus(srv, StatusWaitingReboot); err != nil {
		return failServer(srv, err, "error actualizando estado WAITING_REBOOT")
	}
	postRebootIP, err := waitForBootstrapIP(srv.VMName, postRebootIPTimeoutSeconds)
	if err != nil {
		return failServer(srv, err, "error obteniendo IP post-reboot")
	}
	client, err = WaitForSSH(postRebootIP, sshWaitTimeoutSeconds)
	if err != nil {
		return failServer(srv, err, "error esperando SSH post-reboot")
	}
	defer client.Close()

	ipOutput, err := RunSSHCommand(client, "hostname -I | awk '{print $1}'")
	if err != nil {
		return failServer(srv, err, "error obteniendo IP definitiva")
	}
	realIP := strings.TrimSpace(ipOutput)
	if realIP == "" {
		return failServer(srv, errors.New("hostname -I devolvio vacio"), "error obteniendo IP definitiva")
	}

	configMu.Lock()
	srv.IP = realIP
	configMu.Unlock()
	ForgetHostKeyForIP(realIP)
	if err := SaveConfig(configPath); err != nil {
		return failServer(srv, err, "error guardando IP definitiva")
	}
	LogInfo(fmt.Sprintf("%s IP definitiva: %s", srv.Name, srv.IP))

	if err := setServerStatus(srv, StatusConfiguringService); err != nil {
		return failServer(srv, err, "error actualizando estado CONFIGURING_SERVICE")
	}

	if _, err := os.Stat(lb.LocalBinaryPath); os.IsNotExist(err) {
		return failServer(srv, fmt.Errorf("binario no encontrado en ruta local: %s", lb.LocalBinaryPath), "error validando binario")
	}

	remoteBinaryPath := "/root/" + lb.BinaryOriginalName
	if err := SCPUploadFile(client, lb.LocalBinaryPath, remoteBinaryPath); err != nil {
		return failServer(srv, err, "error transfiriendo binario")
	}
	if _, err := RunSSHCommand(client, "chmod +x "+shellEscapeArg(remoteBinaryPath)); err != nil {
		return failServer(srv, err, "error aplicando permisos al binario")
	}

	serviceContent := fmt.Sprintf(`[Unit]
Description=%s service
After=network.target
[Service]
Restart=always
RestartSec=1s
ExecStart=%s %d
[Install]
WantedBy=multi-user.target
`, lb.ServiceName, remoteBinaryPath, lb.ServicePort)
	servicePath := "/etc/systemd/system/" + lb.ServiceName + ".service"
	serviceCmd := fmt.Sprintf("cat > %s << 'EOF'\n%s\nEOF", shellQuote(servicePath), serviceContent)
	if _, err := RunSSHCommand(client, serviceCmd); err != nil {
		return failServer(srv, err, "error escribiendo unit file systemd")
	}

	enableCmd := fmt.Sprintf("systemctl daemon-reload && systemctl enable %s && systemctl start %s", shellEscapeArg(lb.ServiceName), shellEscapeArg(lb.ServiceName))
	if _, err := RunSSHCommand(client, enableCmd); err != nil {
		return failServer(srv, err, "error habilitando/iniciando servicio systemd")
	}

	balancerClient, err := WaitForSSH(lb.IP, sshWaitTimeoutSeconds)
	if err != nil {
		return failServer(srv, err, "error conectando al balanceador padre")
	}
	defer balancerClient.Close()

	if err := AddServerToHAProxy(balancerClient, srv.Name, srv.IP, lb.ServicePort); err != nil {
		return failServer(srv, err, "error agregando servidor a HAProxy")
	}

	if err := setServerStatus(srv, StatusReady); err != nil {
		return failServer(srv, err, "error actualizando estado READY")
	}
	LogInfo(srv.Name + " listo")
	return nil
}

func waitForBootstrapIP(vmName string, maxSeconds int) (string, error) {
	fmt.Printf("[VMSETUP] Waiting bootstrap IP for %s (timeout=%ds)\n", vmName, maxSeconds)
	deadline := time.Now().Add(time.Duration(maxSeconds) * time.Second)
	rejectCount := 0

	for {
		output, err := RunVBoxCommand("guestproperty", "get", vmName, "/VirtualBox/GuestInfo/Net/0/V4/IP")
		if err == nil {
			if rawIP := parseGuestPropertyIP(output); rawIP != "" {
				if isValidIPAddress(rawIP) {
					fmt.Printf("[VMSETUP] Bootstrap IP for %s: %s (VALID)\n", vmName, rawIP)
					return rawIP, nil
				} else {
					rejectCount++
					if rejectCount%10 == 0 {
						fmt.Printf("[VMSETUP] Rejecting temporary IP %s for %s (APIPA/invalid), waiting for real DHCP IP...\n", rawIP, vmName)
					}
				}
			}
		}

		if time.Now().After(deadline) {
			return "", fmt.Errorf("timeout getting bootstrap IP for %s after %d seconds", vmName, maxSeconds)
		}
		time.Sleep(3 * time.Second)
	}
}

func parseGuestPropertyIP(output string) string {
	line := strings.TrimSpace(output)
	if line == "" {
		return ""
	}
	if strings.Contains(line, "No value set") {
		return ""
	}
	if strings.HasPrefix(line, "Value:") {
		return strings.TrimSpace(strings.TrimPrefix(line, "Value:"))
	}
	return ""
}

func isValidIPAddress(ip string) bool {
	// Reject APIPA (169.254.x.x) - these are temporary link-local addresses
	if strings.HasPrefix(ip, "169.254.") {
		return false
	}
	// Accept valid DHCP addresses (typically 192.168.x.x in this environment)
	if strings.HasPrefix(ip, "192.168.") || strings.HasPrefix(ip, "10.") {
		return true
	}
	// For other subnets, accept as long as it's not APIPA
	return !strings.HasPrefix(ip, "169.254.")
}

func setLoadBalancerStatus(lb *LoadBalancer, status string) error {
	configMu.Lock()
	lb.Status = status
	configMu.Unlock()
	if err := SaveConfig(configPath); err != nil {
		return err
	}
	LogInfo(fmt.Sprintf("%s -> %s", lb.Name, status))
	return nil
}

func setServerStatus(srv *Server, status string) error {
	configMu.Lock()
	srv.Status = status
	configMu.Unlock()
	if err := SaveConfig(configPath); err != nil {
		return err
	}
	LogInfo(fmt.Sprintf("%s -> %s", srv.Name, status))
	return nil
}

func failLoadBalancer(lb *LoadBalancer, cause error, context string) error {
	_ = setLoadBalancerStatus(lb, StatusError)
	wrapped := fmt.Errorf("%s (%s): %w", context, lb.Name, cause)
	LogError(wrapped.Error())
	return wrapped
}

func failServer(srv *Server, cause error, context string) error {
	_ = setServerStatus(srv, StatusError)
	wrapped := fmt.Errorf("%s (%s): %w", context, srv.Name, cause)
	LogError(wrapped.Error())
	return wrapped
}

func isExpectedRebootDisconnect(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "closed") ||
		strings.Contains(msg, "eof") ||
		strings.Contains(msg, "reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "remote command exited without exit status") ||
		strings.Contains(msg, "remote command exited") ||
		strings.Contains(msg, "exit signal")
}

func shellEscapeArg(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func shellEscapeSed(s string) string {
	replacer := strings.NewReplacer(`\\`, `\\\\`, `/`, `\\/`, `&`, `\\&`)
	return replacer.Replace(s)
}
