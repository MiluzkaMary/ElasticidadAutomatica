package main

import (
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

const baseHAProxyConfig = `global
	log /dev/log	local0
	log /dev/log	local1 notice
	chroot /var/lib/haproxy
	stats socket /run/haproxy/admin.sock mode 660 level admin
	stats timeout 30s
	user haproxy
	group haproxy
	daemon

defaults
	log	global
	mode	http
	option	httplog
	option	dontlognull
	timeout connect 5000
	timeout client	50000
	timeout server	50000
	errorfile 400 /etc/haproxy/errors/400.http
	errorfile 403 /etc/haproxy/errors/403.http
	errorfile 408 /etc/haproxy/errors/408.http
	errorfile 500 /etc/haproxy/errors/500.http
	errorfile 502 /etc/haproxy/errors/502.http
	errorfile 503 /etc/haproxy/errors/503.http
	errorfile 504 /etc/haproxy/errors/504.http

frontend http_front
	bind *:80
	default_backend http_back

backend http_back
	balance roundrobin
`

func WriteBaseHAProxyConfig(client *ssh.Client) error {
	fmt.Printf("[HAPROXY] Writing Debian-compatible haproxy.cfg\n")

	if err := writeHAProxyConfig(client, baseHAProxyConfig); err != nil {
		return err
	}

	if err := validateHAProxyConfig(client); err != nil {
		return err
	}

	if _, err := RunSSHCommand(client, "systemctl restart haproxy"); err != nil {
		return fmt.Errorf("failed to restart haproxy: %w", err)
	}

	fmt.Printf("[HAPROXY] Base haproxy.cfg written and haproxy restarted successfully\n")
	return nil
}

func AddServerToHAProxy(balancerClient *ssh.Client, serverName, serverIP string, port int) error {
	fmt.Printf("[HAPROXY] Adding server %s (%s:%d) to haproxy.cfg\n", serverName, serverIP, port)

	currentConfig, err := ReadHAProxyConfig(balancerClient)
	if err != nil {
		return err
	}

	serverLine := fmt.Sprintf("    server %s %s:%d check", serverName, serverIP, port)
	lines := strings.Split(currentConfig, "\n")
	insertIndex := len(lines)

	backendIndex := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "backend http_back" {
			backendIndex = i
			break
		}
	}

	if backendIndex >= 0 {
		insertIndex = len(lines)
		for i := backendIndex + 1; i < len(lines); i++ {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "" {
				continue
			}
			if !strings.HasPrefix(lines[i], " ") && !strings.HasPrefix(lines[i], "\t") {
				insertIndex = i
				break
			}
		}
	}

	for _, line := range lines {
		if strings.TrimSpace(line) == strings.TrimSpace(serverLine) {
			fmt.Printf("[HAPROXY] Server line already exists, reloading haproxy only\n")
			_, reloadErr := RunSSHCommand(balancerClient, "systemctl reload haproxy")
			if reloadErr != nil {
				return fmt.Errorf("failed to reload haproxy: %w", reloadErr)
			}
			return nil
		}
	}

	updatedLines := append([]string{}, lines[:insertIndex]...)
	updatedLines = append(updatedLines, serverLine)
	updatedLines = append(updatedLines, lines[insertIndex:]...)
	updatedConfig := strings.Join(updatedLines, "\n")

	if err := writeHAProxyConfig(balancerClient, updatedConfig); err != nil {
		return err
	}

	if err := validateHAProxyConfig(balancerClient); err != nil {
		return err
	}

	if _, err := RunSSHCommand(balancerClient, "systemctl reload haproxy"); err != nil {
		return fmt.Errorf("failed to reload haproxy: %w", err)
	}

	fmt.Printf("[HAPROXY] Server %s added and haproxy reloaded\n", serverName)
	return nil
}

func RemoveServerFromHAProxy(balancerClient *ssh.Client, serverName string) error {
	fmt.Printf("[HAPROXY] Removing server %s from haproxy.cfg\n", serverName)

	currentConfig, err := ReadHAProxyConfig(balancerClient)
	if err != nil {
		return err
	}

	pattern := "server " + serverName + " "
	lines := strings.Split(currentConfig, "\n")
	updatedLines := make([]string, 0, len(lines))
	removed := false

	for _, line := range lines {
		if strings.Contains(line, pattern) {
			removed = true
			continue
		}
		updatedLines = append(updatedLines, line)
	}

	if !removed {
		fmt.Printf("[HAPROXY] No matching server line found for %s\n", serverName)
	}

	updatedConfig := strings.Join(updatedLines, "\n")
	if err := writeHAProxyConfig(balancerClient, updatedConfig); err != nil {
		return err
	}

	if err := validateHAProxyConfig(balancerClient); err != nil {
		return err
	}

	if _, err := RunSSHCommand(balancerClient, "systemctl reload haproxy"); err != nil {
		return fmt.Errorf("failed to reload haproxy: %w", err)
	}

	fmt.Printf("[HAPROXY] Server %s removed and haproxy reloaded\n", serverName)
	return nil
}

func ReadHAProxyConfig(client *ssh.Client) (string, error) {
	fmt.Printf("[HAPROXY] Reading /etc/haproxy/haproxy.cfg\n")
	output, err := RunSSHCommand(client, "cat /etc/haproxy/haproxy.cfg")
	if err != nil {
		return "", fmt.Errorf("failed to read haproxy.cfg: %w", err)
	}
	return output, nil
}

func EnsureHAProxyInstalled(client *ssh.Client) error {
	fmt.Printf("[HAPROXY] Ensuring HAProxy is installed and running\n")

	statusOutput, statusErr := RunSSHCommand(client, "systemctl is-active haproxy")
	status := strings.TrimSpace(statusOutput)

	if status != "active" {
		if statusErr != nil {
			fmt.Printf("[HAPROXY] systemctl is-active returned error: %v\n", statusErr)
		}
		fmt.Printf("[HAPROXY] HAProxy not active (status=%q), installing\n", status)
		if _, err := RunSSHCommand(client, "apt-get install -y haproxy"); err != nil {
			return fmt.Errorf("failed to install haproxy: %w", err)
		}
	}

	if _, err := RunSSHCommand(client, "systemctl enable haproxy && systemctl start haproxy"); err != nil {
		return fmt.Errorf("failed to enable/start haproxy: %w", err)
	}

	fmt.Printf("[HAPROXY] HAProxy is enabled and started\n")
	return nil
}

func writeHAProxyConfig(client *ssh.Client, content string) error {
	cmd := fmt.Sprintf("cat > /etc/haproxy/haproxy.cfg << 'HAPROXY_EOF'\n%s\nHAPROXY_EOF", content)
	if _, err := RunSSHCommand(client, cmd); err != nil {
		return fmt.Errorf("failed to write haproxy.cfg: %w", err)
	}
	return nil
}

func validateHAProxyConfig(client *ssh.Client) error {
	if _, err := RunSSHCommand(client, "haproxy -c -f /etc/haproxy/haproxy.cfg"); err != nil {
		return fmt.Errorf("haproxy config validation failed: %w", err)
	}
	return nil
}

func replaceHAProxySection(config, sectionHeader, sectionBody string) (string, error) {
	lines := strings.Split(config, "\n")
	headerIndex := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == sectionHeader {
			headerIndex = i
			break
		}
	}

	replacementLines := strings.Split(strings.TrimRight(sectionBody, "\n"), "\n")
	if headerIndex == -1 {
		trimmed := strings.TrimRight(config, "\n")
		if trimmed == "" {
			return strings.Join(replacementLines, "\n") + "\n", nil
		}
		return trimmed + "\n\n" + strings.Join(replacementLines, "\n") + "\n", nil
	}

	endIndex := len(lines)
	for i := headerIndex + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(lines[i], " ") && !strings.HasPrefix(lines[i], "\t") {
			endIndex = i
			break
		}
	}

	updatedLines := append([]string{}, lines[:headerIndex]...)
	updatedLines = append(updatedLines, replacementLines...)
	updatedLines = append(updatedLines, lines[endIndex:]...)
	return strings.Join(updatedLines, "\n"), nil
}
