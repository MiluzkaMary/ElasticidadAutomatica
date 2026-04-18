package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const defaultServicePort = 8000

func RegisterHandlers(mux *http.ServeMux) {
	mux.HandleFunc("/api/events", handleEventsSSE)
	mux.HandleFunc("/api/status", handleStatus)
	mux.HandleFunc("/api/binary", handleUploadBinary)
	mux.HandleFunc("/api/balancer", handleBalancerRoot)
	mux.HandleFunc("/api/balancer/", handleBalancerByID)
	mux.HandleFunc("/api/server/", handleServerByID)
	mux.HandleFunc("/api/autoscaler/config", handleAutoscalerConfig)
	mux.HandleFunc("/api/autoscaler/toggle", handleAutoscalerToggle)
}

func handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sub := SubscribeSSE()
	defer UnsubscribeSSE(sub)

	for {
		select {
		case <-r.Context().Done():
			return
		case evt := <-sub:
			payload, err := json.Marshal(evt)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	type serverStatusResponse struct {
		ID          string    `json:"id"`
		Name        string    `json:"name"`
		VMName      string    `json:"vmName"`
		IP          string    `json:"ip"`
		Status      string    `json:"status"`
		AutoCreated bool      `json:"autoCreated"`
		CreatedAt   time.Time `json:"createdAt"`
		CPUAverage  float64   `json:"cpuAverage"`
	}

	type balancerStatusResponse struct {
		ID                 string                 `json:"id"`
		Name               string                 `json:"name"`
		VMName             string                 `json:"vmName"`
		IP                 string                 `json:"ip"`
		Status             string                 `json:"status"`
		BinaryOriginalName string                 `json:"binaryOriginalName"`
		LocalBinaryPath    string                 `json:"localBinaryPath"`
		ServiceName        string                 `json:"serviceName"`
		ServicePort        int                    `json:"servicePort"`
		Servers            []serverStatusResponse `json:"servers"`
	}

	configMu.RLock()
	lbs := make([]balancerStatusResponse, 0, len(cfg.LoadBalancers))
	for i := range cfg.LoadBalancers {
		lb := &cfg.LoadBalancers[i]
		lbResp := balancerStatusResponse{
			ID:                 lb.ID,
			Name:               lb.Name,
			VMName:             lb.VMName,
			IP:                 lb.IP,
			Status:             lb.Status,
			BinaryOriginalName: lb.BinaryOriginalName,
			LocalBinaryPath:    lb.LocalBinaryPath,
			ServiceName:        lb.ServiceName,
			ServicePort:        lb.ServicePort,
			Servers:            make([]serverStatusResponse, 0, len(lb.Servers)),
		}

		for j := range lb.Servers {
			srv := &lb.Servers[j]
			lbResp.Servers = append(lbResp.Servers, serverStatusResponse{
				ID:          srv.ID,
				Name:        srv.Name,
				VMName:      srv.VMName,
				IP:          srv.IP,
				Status:      srv.Status,
				AutoCreated: srv.AutoCreated,
				CreatedAt:   srv.CreatedAt,
				CPUAverage:  GetCPUAverage(srv),
			})
		}

		lbs = append(lbs, lbResp)
	}

	autoscalerCfg := cfg.Autoscaler
	eventLog := append([]EventEntry(nil), cfg.EventLog...)
	if len(eventLog) > 50 {
		eventLog = eventLog[len(eventLog)-50:]
	}
	configMu.RUnlock()

	scalingMu.Lock()
	scaling := scalingInProgress
	scalingMu.Unlock()

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"loadbalancers":     lbs,
		"autoscaler":        autoscalerCfg,
		"scalingInProgress": scaling,
		"eventLog":          eventLog,
	})
}

func handleUploadBinary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	if err := r.ParseMultipartForm(256 << 20); err != nil {
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid multipart form"})
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file"})
		return
	}
	defer file.Close()

	servicePort := defaultServicePort
	portStr := strings.TrimSpace(r.FormValue("port"))
	if portStr != "" {
		parsedPort, err := strconv.Atoi(portStr)
		if err != nil || parsedPort <= 0 {
			respondJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid port"})
			return
		}
		servicePort = parsedPort
	}

	exePath, err := os.Executable()
	if err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot resolve executable path"})
		return
	}
	exeDir := filepath.Dir(exePath)

	binaryOriginalName := filepath.Base(header.Filename)
	if binaryOriginalName == "." || binaryOriginalName == string(filepath.Separator) || binaryOriginalName == "" {
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file name"})
		return
	}

	localBinaryPath := filepath.Join(exeDir, binaryOriginalName)
	outFile, err := os.Create(localBinaryPath)
	if err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save file"})
		return
	}
	defer outFile.Close()

	if _, err := io.Copy(outFile, file); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed writing file"})
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"binaryOriginalName": binaryOriginalName,
		"localBinaryPath":    localBinaryPath,
		"servicePort":        servicePort,
	})
}

func handleBalancerRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	if !cloneMu.TryLock() {
		respondJSON(w, http.StatusConflict, map[string]string{"error": "hay un clonado en curso"})
		return
	}
	defer cloneMu.Unlock()

	var req struct {
		BinaryOriginalName string `json:"binaryOriginalName"`
		LocalBinaryPath    string `json:"localBinaryPath"`
		ServicePort        int    `json:"servicePort"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(req.BinaryOriginalName) == "" || strings.TrimSpace(req.LocalBinaryPath) == "" {
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "binaryOriginalName y localBinaryPath son requeridos"})
		return
	}
	if req.ServicePort <= 0 {
		req.ServicePort = defaultServicePort
	}

	serviceName := filepath.Base(req.BinaryOriginalName)
	if strings.TrimSpace(serviceName) == "" || serviceName == "." {
		serviceName = filepath.Base(req.LocalBinaryPath)
	}

	configMu.Lock()
	lb := LoadBalancer{
		ID:                 GenerateID(),
		Name:               fmt.Sprintf("balanceador%d", cfg.BalancerCounter),
		VMName:             fmt.Sprintf("balanceador%d", cfg.BalancerCounter),
		Status:             StatusPending,
		BinaryOriginalName: req.BinaryOriginalName,
		LocalBinaryPath:    req.LocalBinaryPath,
		ServiceName:        serviceName,
		ServicePort:        req.ServicePort,
		Servers:            []Server{},
	}
	cfg.BalancerCounter++
	cfg.LoadBalancers = append(cfg.LoadBalancers, lb)
	idx := len(cfg.LoadBalancers) - 1
	lbID := cfg.LoadBalancers[idx].ID
	lbPtr := &cfg.LoadBalancers[idx]
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save config"})
		return
	}

	LogInfo("Creacion de balanceador encolada: " + lbPtr.Name)
	go func(target *LoadBalancer) {
		if err := CreateBalancerVM(target); err != nil {
			LogError("Error creando balanceador " + target.Name + ": " + err.Error())
		}
	}(lbPtr)

	respondJSON(w, http.StatusAccepted, map[string]string{"id": lbID})
}

func handleBalancerByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/balancer/")
	if path == "" {
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	parts := strings.Split(path, "/")
	balancerID := parts[0]

	if len(parts) == 1 && r.Method == http.MethodDelete {
		deleteBalancer(w, balancerID)
		return
	}
	if len(parts) == 2 && parts[1] == "haproxy" && r.Method == http.MethodGet {
		getBalancerHAProxy(w, balancerID)
		return
	}
	if len(parts) == 2 && parts[1] == "server" && r.Method == http.MethodPost {
		createServerInBalancer(w, balancerID)
		return
	}

	respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}

func deleteBalancer(w http.ResponseWriter, balancerID string) {
	configMu.Lock()
	lbIndex := -1
	for i := range cfg.LoadBalancers {
		if cfg.LoadBalancers[i].ID == balancerID {
			lbIndex = i
			break
		}
	}
	if lbIndex == -1 {
		configMu.Unlock()
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "load balancer not found"})
		return
	}

	lbCopy := cfg.LoadBalancers[lbIndex]
	configMu.Unlock()

	var balancerClient *ssh.Client
	if strings.TrimSpace(lbCopy.IP) != "" {
		client, err := NewSSHClient(lbCopy.IP)
		if err == nil {
			balancerClient = client
			defer balancerClient.Close()
		}
	}

	for i := range lbCopy.Servers {
		srv := lbCopy.Servers[i]
		if balancerClient != nil {
			if err := RemoveServerFromHAProxy(balancerClient, srv.Name); err != nil {
				respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed removing server from haproxy"})
				return
			}
		}
		if err := VBoxPowerOff(srv.VMName); err != nil {
			respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed powering off server VM"})
			return
		}
		if err := VBoxDeleteVM(srv.VMName); err != nil {
			respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed deleting server VM"})
			return
		}
	}

	if err := VBoxPowerOff(lbCopy.VMName); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed powering off balancer VM"})
		return
	}
	if err := VBoxDeleteSnapshot(lbCopy.VMName, BaseSnapshotName); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed deleting balancer snapshot"})
		return
	}
	if err := VBoxDeleteVM(lbCopy.VMName); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed deleting balancer VM"})
		return
	}

	configMu.Lock()
	for i := range cfg.LoadBalancers {
		if cfg.LoadBalancers[i].ID == balancerID {
			cfg.LoadBalancers = append(cfg.LoadBalancers[:i], cfg.LoadBalancers[i+1:]...)
			break
		}
	}
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save config"})
		return
	}

	LogInfo("Balanceador eliminado: " + lbCopy.Name)
	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func getBalancerHAProxy(w http.ResponseWriter, balancerID string) {
	configMu.RLock()
	lbIP := ""
	found := false
	for i := range cfg.LoadBalancers {
		if cfg.LoadBalancers[i].ID == balancerID {
			lbIP = cfg.LoadBalancers[i].IP
			found = true
			break
		}
	}
	configMu.RUnlock()

	if !found {
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "load balancer not found"})
		return
	}
	if strings.TrimSpace(lbIP) == "" {
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "load balancer has no IP yet"})
		return
	}

	client, err := NewSSHClient(lbIP)
	if err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed connecting to balancer"})
		return
	}
	defer client.Close()

	cfgText, err := ReadHAProxyConfig(client)
	if err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed reading haproxy config"})
		return
	}

	respondJSON(w, http.StatusOK, map[string]string{"config": cfgText})
}

func createServerInBalancer(w http.ResponseWriter, balancerID string) {
	configMu.Lock()
	lbIndex := -1
	for i := range cfg.LoadBalancers {
		if cfg.LoadBalancers[i].ID == balancerID {
			lbIndex = i
			break
		}
	}
	if lbIndex == -1 {
		configMu.Unlock()
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "load balancer not found"})
		return
	}

	srv := Server{
		ID:          GenerateID(),
		Name:        fmt.Sprintf("servidor%d", cfg.ServerCounter),
		VMName:      fmt.Sprintf("servidor%d", cfg.ServerCounter),
		Status:      StatusPending,
		AutoCreated: false,
		CreatedAt:   time.Now().UTC(),
		CPUHistory:  []float64{},
	}
	cfg.ServerCounter++
	cfg.LoadBalancers[lbIndex].Servers = append(cfg.LoadBalancers[lbIndex].Servers, srv)
	srvIndex := len(cfg.LoadBalancers[lbIndex].Servers) - 1
	srvID := cfg.LoadBalancers[lbIndex].Servers[srvIndex].ID
	srvPtr := &cfg.LoadBalancers[lbIndex].Servers[srvIndex]
	lbPtr := &cfg.LoadBalancers[lbIndex]
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save config"})
		return
	}

	LogInfo("Creacion de servidor encolada: " + srvPtr.Name)
	go func(server *Server, balancer *LoadBalancer) {
		if err := CreateServerVM(server, balancer); err != nil {
			LogError("Error creando servidor " + server.Name + ": " + err.Error())
		}
	}(srvPtr, lbPtr)

	respondJSON(w, http.StatusAccepted, map[string]string{"id": srvID})
}

func handleServerByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/server/")
	if path == "" {
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	parts := strings.Split(path, "/")
	serverID := parts[0]

	if len(parts) == 1 && r.Method == http.MethodDelete {
		deleteServer(w, serverID)
		return
	}
	if len(parts) == 2 && parts[1] == "simulate" && r.Method == http.MethodPost {
		simulateLoad(w, serverID)
		return
	}
	if len(parts) == 3 && parts[1] == "simulate" && parts[2] == "stop" && r.Method == http.MethodPost {
		stopSimulateLoad(w, serverID)
		return
	}

	respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}

func deleteServer(w http.ResponseWriter, serverID string) {
	configMu.Lock()
	found := false
	lbID := ""
	lbIP := ""
	srvName := ""
	srvVMName := ""
	for i := range cfg.LoadBalancers {
		lb := &cfg.LoadBalancers[i]
		for j := range lb.Servers {
			srv := &lb.Servers[j]
			if srv.ID == serverID {
				found = true
				lbID = lb.ID
				lbIP = lb.IP
				srvName = srv.Name
				srvVMName = srv.VMName
				break
			}
		}
		if found {
			break
		}
	}
	configMu.Unlock()

	if !found {
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		return
	}

	balancerClient, err := NewSSHClient(lbIP)
	if err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed connecting to balancer"})
		return
	}
	defer balancerClient.Close()

	if err := RemoveServerFromHAProxy(balancerClient, srvName); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed removing server from haproxy"})
		return
	}
	if err := VBoxPowerOff(srvVMName); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed powering off server VM"})
		return
	}
	if err := VBoxDeleteVM(srvVMName); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed deleting server VM"})
		return
	}

	configMu.Lock()
	for i := range cfg.LoadBalancers {
		if cfg.LoadBalancers[i].ID != lbID {
			continue
		}
		servers := cfg.LoadBalancers[i].Servers
		for j := range servers {
			if servers[j].ID == serverID {
				cfg.LoadBalancers[i].Servers = append(servers[:j], servers[j+1:]...)
				break
			}
		}
		break
	}
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save config"})
		return
	}

	LogInfo("Servidor eliminado: " + srvName)
	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func simulateLoad(w http.ResponseWriter, serverID string) {
	configMu.Lock()
	found := false
	srvName := ""
	srvIP := ""
	for i := range cfg.LoadBalancers {
		for j := range cfg.LoadBalancers[i].Servers {
			srv := &cfg.LoadBalancers[i].Servers[j]
			if srv.ID == serverID {
				found = true
				srvName = srv.Name
				srvIP = srv.IP
				break
			}
		}
		if found {
			break
		}
	}
	configMu.Unlock()

	if !found {
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		return
	}

	client, err := NewSSHClient(srvIP)
	if err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed connecting to server"})
		return
	}
	defer client.Close()

	if _, err := RunSSHCommand(client, "command -v stress-ng >/dev/null 2>&1 || apt-get install -y stress-ng"); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed installing stress-ng"})
		return
	}
	if _, err := RunSSHCommand(client, "nohup stress-ng --cpu 1 --cpu-load 85 --timeout 180s > /dev/null 2>&1 &"); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed starting stress-ng"})
		return
	}

	LogInfo("Simulacion de carga iniciada en " + srvName)
	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func stopSimulateLoad(w http.ResponseWriter, serverID string) {
	configMu.Lock()
	found := false
	srvName := ""
	srvIP := ""
	for i := range cfg.LoadBalancers {
		for j := range cfg.LoadBalancers[i].Servers {
			srv := &cfg.LoadBalancers[i].Servers[j]
			if srv.ID == serverID {
				found = true
				srvName = srv.Name
				srvIP = srv.IP
				break
			}
		}
		if found {
			break
		}
	}
	configMu.Unlock()

	if !found {
		respondJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		return
	}

	client, err := NewSSHClient(srvIP)
	if err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed connecting to server"})
		return
	}
	defer client.Close()

	if _, err := RunSSHCommand(client, "pkill -f stress-ng >/dev/null 2>&1 || true; killall -q stress-ng >/dev/null 2>&1 || true; true"); err != nil {
		LogWarn("No se pudo confirmar detencion de stress-ng en " + srvName + ": " + err.Error())
	}

	LogInfo("Simulacion de carga detenida en " + srvName)
	respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func handleAutoscalerConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	var req struct {
		UpperThreshold            *float64 `json:"upperThreshold"`
		LowerThreshold            *float64 `json:"lowerThreshold"`
		SampleIntervalSeconds     *int     `json:"sampleIntervalSeconds"`
		EvaluationIntervalSeconds *int     `json:"evaluationIntervalSeconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	configMu.Lock()
	if req.UpperThreshold != nil {
		cfg.Autoscaler.UpperThreshold = *req.UpperThreshold
	}
	if req.LowerThreshold != nil {
		cfg.Autoscaler.LowerThreshold = *req.LowerThreshold
	}
	if req.SampleIntervalSeconds != nil && *req.SampleIntervalSeconds > 0 {
		cfg.Autoscaler.SampleIntervalSeconds = *req.SampleIntervalSeconds
	}
	if req.EvaluationIntervalSeconds != nil && *req.EvaluationIntervalSeconds > 0 {
		cfg.Autoscaler.EvaluationIntervalSeconds = *req.EvaluationIntervalSeconds
	}
	updated := cfg.Autoscaler
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save config"})
		return
	}

	LogInfo("Configuracion de autoscaler actualizada")
	respondJSON(w, http.StatusOK, map[string]interface{}{"autoscaler": updated})
}

func handleAutoscalerToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	configMu.Lock()
	cfg.Autoscaler.Enabled = !cfg.Autoscaler.Enabled
	enabled := cfg.Autoscaler.Enabled
	configMu.Unlock()

	if err := SaveConfig(configPath); err != nil {
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save config"})
		return
	}

	if enabled {
		LogInfo("Autoscaler reanudado")
	} else {
		LogInfo("Autoscaler pausado")
	}

	respondJSON(w, http.StatusOK, map[string]bool{"enabled": enabled})
}

func respondJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
