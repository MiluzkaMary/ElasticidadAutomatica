package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

func NewSSHClient(ip string) (*ssh.Client, error) {
	fmt.Printf("[SSH] Creating client for %s\n", ip)

	configMu.RLock()
	if cfg == nil {
		configMu.RUnlock()
		return nil, errors.New("config is not initialized")
	}
	sshKeyPath := cfg.SSHKeyPath
	configMu.RUnlock()

	fmt.Printf("[SSH] Reading private key from %s\n", sshKeyPath)
	keyBytes, err := os.ReadFile(sshKeyPath)
	if err != nil {
		return nil, fmt.Errorf("failed reading private key: %w", err)
	}

	signer, err := ssh.ParsePrivateKey(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("failed parsing private key: %w", err)
	}

	sshConfig := &ssh.ClientConfig{
		User:            "root",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         30 * time.Second,
	}

	addr := net.JoinHostPort(ip, "22")
	fmt.Printf("[SSH] Dialing %s\n", addr)
	client, err := ssh.Dial("tcp", addr, sshConfig)
	if err != nil {
		return nil, fmt.Errorf("ssh dial failed to %s: %w", addr, err)
	}

	fmt.Printf("[SSH] Connected to %s\n", addr)
	return client, nil
}

func RunSSHCommand(client *ssh.Client, command string) (string, error) {
	fmt.Printf("[SSH] Running command: %s\n", command)

	session, err := client.NewSession()
	if err != nil {
		fmt.Printf("[SSH] Failed creating session: %v\n", err)
		return "", fmt.Errorf("failed creating ssh session: %w", err)
	}
	defer session.Close()

	type result struct {
		output []byte
		err    error
	}

	resultCh := make(chan result, 1)
	go func() {
		output, runErr := session.CombinedOutput(command)
		resultCh <- result{output: output, err: runErr}
	}()

	select {
	case res := <-resultCh:
		out := string(res.output)
		fmt.Printf("[SSH] Command output:\n%s\n", out)
		if res.err != nil {
			fmt.Printf("[SSH] Command error: %v\n", res.err)
			return out, fmt.Errorf("command failed: %w", res.err)
		}
		fmt.Printf("[SSH] Command finished successfully\n")
		return out, nil
	case <-time.After(60 * time.Second):
		_ = session.Close()
		err := fmt.Errorf("ssh command timed out after 60 seconds: %s", command)
		fmt.Printf("[SSH] %v\n", err)
		return "", err
	}
}

func WaitForSSH(ip string, timeoutSeconds int) (*ssh.Client, error) {
	fmt.Printf("[SSH] Waiting for SSH on %s (timeout=%ds)\n", ip, timeoutSeconds)

	deadline := time.Now().Add(time.Duration(timeoutSeconds) * time.Second)
	for {
		client, err := NewSSHClient(ip)
		if err == nil {
			fmt.Printf("[SSH] SSH is available on %s\n", ip)
			return client, nil
		}

		fmt.Printf("[SSH] Connection attempt to %s failed: %v\n", ip, err)
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timeout waiting for SSH on %s after %d seconds", ip, timeoutSeconds)
		}

		time.Sleep(5 * time.Second)
	}
}

func ForgetHostKeyForIP(ip string) {
	trimmed := strings.TrimSpace(ip)
	if trimmed == "" {
		return
	}

	cmd := exec.Command("ssh-keygen", "-R", trimmed)
	output, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("[SSH] Warning: failed cleaning known_hosts entry for %s: %v\n", trimmed, err)
		return
	}

	out := strings.TrimSpace(string(output))
	if out != "" {
		fmt.Printf("[SSH] known_hosts cleanup for %s:\n%s\n", trimmed, out)
	}
}

func SCPUploadFile(client *ssh.Client, localPath string, remotePath string) error {
	fmt.Printf("[SCP] Upload starting: %s -> %s\n", localPath, remotePath)

	fileBytes, err := os.ReadFile(localPath)
	if err != nil {
		return fmt.Errorf("failed to read local file %s: %w", localPath, err)
	}

	fileName := filepath.Base(localPath)
	fileSize := len(fileBytes)

	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("failed creating scp session: %w", err)
	}
	defer session.Close()

	stdin, err := session.StdinPipe()
	if err != nil {
		return fmt.Errorf("failed opening scp stdin: %w", err)
	}

	stdout, err := session.StdoutPipe()
	if err != nil {
		return fmt.Errorf("failed opening scp stdout: %w", err)
	}

	stderr, err := session.StderrPipe()
	if err != nil {
		return fmt.Errorf("failed opening scp stderr: %w", err)
	}

	scpCmd := fmt.Sprintf("scp -t %s", shellQuote(remotePath))
	fmt.Printf("[SCP] Executing remote command: %s\n", scpCmd)
	if err := session.Start(scpCmd); err != nil {
		return fmt.Errorf("failed starting scp remote command: %w", err)
	}

	header := fmt.Sprintf("C0755 %d %s\n", fileSize, fileName)
	if _, err := io.WriteString(stdin, header); err != nil {
		return fmt.Errorf("failed sending scp header: %w", err)
	}

	if err := readSCPResponse(stdout, stderr, "after header"); err != nil {
		return err
	}

	if _, err := stdin.Write(fileBytes); err != nil {
		return fmt.Errorf("failed sending file contents: %w", err)
	}

	if _, err := stdin.Write([]byte{0}); err != nil {
		return fmt.Errorf("failed sending end-of-transfer byte: %w", err)
	}

	if err := readSCPResponse(stdout, stderr, "after file transfer"); err != nil {
		return err
	}

	if err := stdin.Close(); err != nil {
		return fmt.Errorf("failed closing scp stdin: %w", err)
	}

	if err := session.Wait(); err != nil {
		return fmt.Errorf("scp session failed: %w", err)
	}

	fmt.Printf("[SCP] Upload finished: %s -> %s\n", localPath, remotePath)
	return nil
}

func readSCPResponse(stdout io.Reader, stderr io.Reader, stage string) error {
	ack := make([]byte, 1)
	if _, err := io.ReadFull(stdout, ack); err != nil {
		return fmt.Errorf("failed reading scp response %s: %w", stage, err)
	}

	switch ack[0] {
	case 0:
		return nil
	case 1, 2:
		msg, _ := readSCPLine(stdout)
		if strings.TrimSpace(msg) == "" {
			stderrBytes, _ := io.ReadAll(stderr)
			msg = string(stderrBytes)
		}
		return fmt.Errorf("scp remote error %s: %s", stage, strings.TrimSpace(msg))
	default:
		return fmt.Errorf("unexpected scp ack byte %d %s", ack[0], stage)
	}
}

func readSCPLine(r io.Reader) (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		_, err := r.Read(buf)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return b.String(), nil
			}
			return "", err
		}
		if buf[0] == '\n' {
			return b.String(), nil
		}
		b.WriteByte(buf[0])
	}
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
