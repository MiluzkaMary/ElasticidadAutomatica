package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func StartMonitor() {
	go func() {
		failureCounts := make(map[string]int)
		fmt.Printf("[MONITOR] Monitor iniciado\n")

		for {
			sampleSeconds, evalSeconds := getMonitorIntervals()
			time.Sleep(time.Duration(sampleSeconds) * time.Second)

			targets := getReadyServerTargets()
			maxSamples := evalSeconds / sampleSeconds
			if maxSamples < 1 {
				maxSamples = 1
			}

			if len(targets) > 0 {
				fmt.Printf("[MONITOR] Muestrando %d servidores (maxSamples=%d, keepLast=%ds)\n", len(targets), maxSamples, evalSeconds)
			}

			for _, target := range targets {
				pollServerCPU(target.lbIndex, target.serverIndex, target.serverID, target.serverName, target.serverIP, maxSamples, failureCounts)
			}
		}
	}()
}

func GetCPUAverage(server *Server) float64 {
	if server == nil || len(server.CPUHistory) == 0 {
		return 0
	}

	total := 0.0
	for _, value := range server.CPUHistory {
		total += value
	}
	return total / float64(len(server.CPUHistory))
}

func GetGlobalCPUAverage() float64 {
	configMu.RLock()
	defer configMu.RUnlock()

	total := 0.0
	count := 0
	for lbIndex := range cfg.LoadBalancers {
		lb := &cfg.LoadBalancers[lbIndex]
		for srvIndex := range lb.Servers {
			srv := &lb.Servers[srvIndex]
			if srv.Status != StatusReady {
				continue
			}
			total += GetCPUAverage(srv)
			count++
		}
	}

	if count == 0 {
		return 0
	}
	return total / float64(count)
}

func GetBalancerCPUAverage(lb *LoadBalancer) float64 {
	if lb == nil {
		return 0
	}

	total := 0.0
	count := 0
	for i := range lb.Servers {
		srv := &lb.Servers[i]
		if srv.Status != StatusReady {
			continue
		}
		total += GetCPUAverage(srv)
		count++
	}

	if count == 0 {
		return 0
	}
	return total / float64(count)
}

type monitorTarget struct {
	lbIndex     int
	serverIndex int
	serverID    string
	serverName  string
	serverIP    string
}

func getMonitorIntervals() (int, int) {
	configMu.RLock()
	defer configMu.RUnlock()

	sample := cfg.Autoscaler.SampleIntervalSeconds
	eval := cfg.Autoscaler.EvaluationIntervalSeconds
	if sample <= 0 {
		sample = 10
	}
	if eval <= 0 {
		eval = 60
	}
	return sample, eval
}

func getReadyServerTargets() []monitorTarget {
	configMu.RLock()
	defer configMu.RUnlock()

	targets := make([]monitorTarget, 0)
	for lbIndex := range cfg.LoadBalancers {
		lb := &cfg.LoadBalancers[lbIndex]
		for srvIndex := range lb.Servers {
			srv := &lb.Servers[srvIndex]
			if srv.Status != StatusReady {
				continue
			}
			targets = append(targets, monitorTarget{
				lbIndex:     lbIndex,
				serverIndex: srvIndex,
				serverID:    srv.ID,
				serverName:  srv.Name,
				serverIP:    srv.IP,
			})
		}
	}
	return targets
}

func pollServerCPU(lbIndex, serverIndex int, serverID, serverName, serverIP string, maxSamples int, failureCounts map[string]int) {
	client, err := NewSSHClient(serverIP)
	if err != nil {
		fmt.Printf("[MONITOR] %s: SSH error - %v\n", serverName, err)
		registerMonitorFailure(lbIndex, serverIndex, serverID, serverName, failureCounts)
		return
	}
	defer client.Close()

	output, err := RunSSHCommand(client, "top -bn1 | grep \"Cpu(s)\" | awk '{print $2+$4}'")
	if err != nil {
		fmt.Printf("[MONITOR] %s: top command error - %v\n", serverName, err)
		registerMonitorFailure(lbIndex, serverIndex, serverID, serverName, failureCounts)
		return
	}

	cpuValue, err := parseCPUValue(output)
	if err != nil {
		fmt.Printf("[MONITOR] %s: CPU parse error, output='%s', error=%v\n", serverName, strings.TrimSpace(output), err)
		registerMonitorFailure(lbIndex, serverIndex, serverID, serverName, failureCounts)
		return
	}

	fmt.Printf("[MONITOR] %s: CPU=%.2f%% (History len=%d, will keep max=%d)\n", serverName, cpuValue, getServerCPUHistoryLength(serverID), maxSamples)

	configMu.Lock()
	if lbIndex < len(cfg.LoadBalancers) && serverIndex < len(cfg.LoadBalancers[lbIndex].Servers) {
		srv := &cfg.LoadBalancers[lbIndex].Servers[serverIndex]
		if srv.ID == serverID && srv.Status == StatusReady {
			srv.CPUHistory = append(srv.CPUHistory, cpuValue)
			if len(srv.CPUHistory) > maxSamples {
				srv.CPUHistory = srv.CPUHistory[len(srv.CPUHistory)-maxSamples:]
			}
			failureCounts[serverID] = 0
			avg := GetCPUAverage(srv)
			fmt.Printf("[MONITOR] %s: History updated, avg=%.2f%%\n", serverName, avg)
		}
	}
	configMu.Unlock()
}

func registerMonitorFailure(lbIndex, serverIndex int, serverID, serverName string, failureCounts map[string]int) {
	failureCounts[serverID]++
	if failureCounts[serverID] < 3 {
		return
	}

	configMu.Lock()
	updated := false
	if lbIndex < len(cfg.LoadBalancers) && serverIndex < len(cfg.LoadBalancers[lbIndex].Servers) {
		srv := &cfg.LoadBalancers[lbIndex].Servers[serverIndex]
		if srv.ID == serverID && srv.Status != StatusUnreachable {
			srv.CPUHistory = []float64{}
			srv.Status = StatusUnreachable
			updated = true
		}
	}
	configMu.Unlock()

	if updated {
		_ = SaveConfig(configPath)
		LogWarn("servidor " + serverName + " sin respuesta SSH, marcado UNREACHABLE")
	}
}

func parseCPUValue(output string) (float64, error) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return 0, fmt.Errorf("empty CPU output")
	}

	first := strings.Fields(trimmed)[0]
	normalized := strings.ReplaceAll(first, ",", ".")
	value, err := strconv.ParseFloat(normalized, 64)
	if err != nil {
		return 0, err
	}
	return value, nil
}

func getServerCPUHistoryLength(serverID string) int {
	configMu.RLock()
	defer configMu.RUnlock()
	for lbIndex := range cfg.LoadBalancers {
		lb := &cfg.LoadBalancers[lbIndex]
		for srvIndex := range lb.Servers {
			srv := &lb.Servers[srvIndex]
			if srv.ID == serverID {
				return len(srv.CPUHistory)
			}
		}
	}
	return 0
}
