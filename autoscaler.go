package main

import (
	"fmt"
	"time"
)

const scaleDownCooldownAfterScaleUp = 60 * time.Second

var scaleDownBlockedUntil time.Time

func StartAutoscaler() {
	go func() {
		fmt.Println("[AUTOSCALER] Autoscaler iniciado")
		for {
			evalSeconds := getEvaluationInterval()
			time.Sleep(time.Duration(evalSeconds) * time.Second)

			configMu.RLock()
			enabled := cfg.Autoscaler.Enabled
			upper := cfg.Autoscaler.UpperThreshold
			lower := cfg.Autoscaler.LowerThreshold
			totalServers := countAllServersUnsafe()
			configMu.RUnlock()

			if !enabled {
				fmt.Println("[AUTOSCALER] Autoscaler deshabilitado, saltando evaluación")
				continue
			}

			scalingMu.Lock()
			if scalingInProgress {
				fmt.Println("[AUTOSCALER] Scaling en progreso, saltando evaluación")
				scalingMu.Unlock()
				continue
			}

			if time.Now().Before(scaleDownBlockedUntil) {
				remaining := time.Until(scaleDownBlockedUntil).Round(time.Second)
				fmt.Printf("[AUTOSCALER] Cooldown post-scale-up activo (%s restantes), saltando evaluación\n", remaining)
				scalingMu.Unlock()
				continue
			}

			globalAvg := GetGlobalCPUAverage()
			fmt.Printf("[AUTOSCALER] EVALUACION: globalCPU=%.2f%%, upper=%.0f%%, lower=%.0f%%, totalServers=%d, enabled=%v\n",
				globalAvg, upper, lower, totalServers, enabled)

			if globalAvg > upper {
				lbID, lbName := findMaxCPUBalancerID()
				if lbID == "" {
					fmt.Printf("[AUTOSCALER] CPU alto pero no hay balanceador con CPU>0\n")
					scalingMu.Unlock()
					continue
				}

				fmt.Printf("[AUTOSCALER] ESCALAR ARRIBA: CPU=%.2f > %.0f, disparando autoscaleUp\n", globalAvg, upper)
				scalingInProgress = true
				scalingMu.Unlock()
				go autoscaleUp(lbID, lbName, globalAvg, upper)
				continue
			}

			if globalAvg < lower && totalServers > 1 {
				lbID, srvID, srvName := findNewestAutoCreatedServerID()
				if lbID == "" || srvID == "" {
					fmt.Printf("[AUTOSCALER] CPU bajo pero no hay servidor auto-creado o es el único\n")
					scalingMu.Unlock()
					continue
				}

				fmt.Printf("[AUTOSCALER] ESCALAR ABAJO: CPU=%.2f < %.0f, disparando autoscaleDown\n", globalAvg, lower)
				scalingInProgress = true
				scalingMu.Unlock()
				go autoscaleDown(lbID, srvID, srvName, globalAvg, lower)
				continue
			}

			scalingMu.Unlock()
		}
	}()
}

func autoscaleUp(lbID, lbName string, globalAvg, upper float64) {
	defer setScalingInProgress(false)

	LogInfo(fmt.Sprintf("Autoscaler: CPU global %.2f > %.2f, agregando servidor en %s", globalAvg, upper, lbName))

	var (
		lbIndex  int
		srvIndex int
		srvName  string
	)

	configMu.Lock()
	lbIndex = -1
	for i := range cfg.LoadBalancers {
		if cfg.LoadBalancers[i].ID == lbID {
			lbIndex = i
			break
		}
	}
	if lbIndex == -1 {
		configMu.Unlock()
		LogError("Autoscaler: balanceador objetivo no encontrado")
		return
	}

	newID := GenerateID()
	srvName = fmt.Sprintf("servidor%d", cfg.ServerCounter)
	newServer := Server{
		ID:          newID,
		Name:        srvName,
		VMName:      srvName,
		Status:      StatusPending,
		AutoCreated: true,
		CreatedAt:   time.Now().UTC(),
		CPUHistory:  []float64{},
	}

	cfg.ServerCounter++
	cfg.LoadBalancers[lbIndex].Servers = append(cfg.LoadBalancers[lbIndex].Servers, newServer)
	srvIndex = len(cfg.LoadBalancers[lbIndex].Servers) - 1
	lbPtr := &cfg.LoadBalancers[lbIndex]
	srvPtr := &cfg.LoadBalancers[lbIndex].Servers[srvIndex]
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		LogError("Autoscaler: error guardando config tras agregar servidor: " + err.Error())
		return
	}

	if err := CreateServerVM(srvPtr, lbPtr); err != nil {
		LogError("Autoscaler: fallo creando servidor " + srvName + ": " + err.Error())
		return
	}

	scalingMu.Lock()
	scaleDownBlockedUntil = time.Now().Add(scaleDownCooldownAfterScaleUp)
	scalingMu.Unlock()
	LogInfo(fmt.Sprintf("Autoscaler: cooldown post-scale-up activado por %ds", int(scaleDownCooldownAfterScaleUp.Seconds())))

	LogInfo("Autoscaler agrego " + srvName)
}

func autoscaleDown(lbID, srvID, srvName string, globalAvg, lower float64) {
	defer setScalingInProgress(false)

	LogInfo(fmt.Sprintf("Autoscaler: CPU global %.2f < %.2f, evaluando eliminacion de %s", globalAvg, lower, srvName))

	var (
		lbIndex   int
		srvIndex  int
		lbIP      string
		srvVMName string
	)

	configMu.RLock()
	lbIndex = -1
	srvIndex = -1
	for i := range cfg.LoadBalancers {
		if cfg.LoadBalancers[i].ID != lbID {
			continue
		}
		lbIndex = i
		lbIP = cfg.LoadBalancers[i].IP
		for j := range cfg.LoadBalancers[i].Servers {
			if cfg.LoadBalancers[i].Servers[j].ID == srvID {
				srvIndex = j
				srvVMName = cfg.LoadBalancers[i].Servers[j].VMName
				break
			}
		}
		break
	}
	configMu.RUnlock()

	if lbIndex == -1 || srvIndex == -1 {
		LogWarn("Autoscaler: servidor objetivo ya no existe")
		return
	}

	balancerClient, err := NewSSHClient(lbIP)
	if err != nil {
		LogError("Autoscaler: no se pudo conectar al balanceador " + lbID + ": " + err.Error())
		return
	}
	defer balancerClient.Close()

	if err := RemoveServerFromHAProxy(balancerClient, srvName); err != nil {
		LogError("Autoscaler: error removiendo servidor de HAProxy: " + err.Error())
		return
	}

	if err := VBoxPowerOff(srvVMName); err != nil {
		LogError("Autoscaler: error apagando VM " + srvVMName + ": " + err.Error())
		return
	}

	if err := VBoxDeleteVM(srvVMName); err != nil {
		LogError("Autoscaler: error eliminando VM " + srvVMName + ": " + err.Error())
		return
	}

	configMu.Lock()
	if lbIndex < len(cfg.LoadBalancers) {
		servers := cfg.LoadBalancers[lbIndex].Servers
		for i := range servers {
			if servers[i].ID == srvID {
				cfg.LoadBalancers[lbIndex].Servers = append(servers[:i], servers[i+1:]...)
				break
			}
		}
	}
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		LogError("Autoscaler: error guardando config tras eliminar servidor: " + err.Error())
		return
	}

	LogInfo("Autoscaler elimino " + srvName)
}

func getEvaluationInterval() int {
	configMu.RLock()
	defer configMu.RUnlock()

	value := cfg.Autoscaler.EvaluationIntervalSeconds
	if value <= 0 {
		value = 60
	}
	return value
}

func findMaxCPUBalancerID() (string, string) {
	configMu.RLock()
	defer configMu.RUnlock()

	bestID := ""
	bestName := ""
	bestAvg := -1.0
	for i := range cfg.LoadBalancers {
		lb := &cfg.LoadBalancers[i]
		avg := GetBalancerCPUAverage(lb)
		if avg > bestAvg {
			bestAvg = avg
			bestID = lb.ID
			bestName = lb.Name
		}
	}

	if bestAvg <= 0 {
		return "", ""
	}
	return bestID, bestName
}

func findNewestAutoCreatedServerID() (string, string, string) {
	configMu.RLock()
	defer configMu.RUnlock()

	selectedLBID := ""
	selectedSrvID := ""
	selectedSrvName := ""
	var selectedCreatedAt time.Time

	for i := range cfg.LoadBalancers {
		lb := &cfg.LoadBalancers[i]
		for j := range lb.Servers {
			srv := &lb.Servers[j]
			if !srv.AutoCreated {
				continue
			}
			if selectedSrvID == "" || srv.CreatedAt.After(selectedCreatedAt) {
				selectedLBID = lb.ID
				selectedSrvID = srv.ID
				selectedSrvName = srv.Name
				selectedCreatedAt = srv.CreatedAt
			}
		}
	}

	return selectedLBID, selectedSrvID, selectedSrvName
}

func countAllServersUnsafe() int {
	total := 0
	for i := range cfg.LoadBalancers {
		total += len(cfg.LoadBalancers[i].Servers)
	}
	return total
}

func setScalingInProgress(value bool) {
	scalingMu.Lock()
	scalingInProgress = value
	scalingMu.Unlock()
}
