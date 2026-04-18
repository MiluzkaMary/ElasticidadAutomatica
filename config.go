package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

const (
	StatusPending             = "PENDING"
	StatusCloning             = "CLONING"
	StatusStarting            = "STARTING"
	StatusWaitingSSH          = "WAITING_SSH"
	StatusConfiguringHostname = "CONFIGURING_HOSTNAME"
	StatusRebooting           = "REBOOTING"
	StatusWaitingReboot       = "WAITING_REBOOT"
	StatusConfiguringService  = "CONFIGURING_SERVICE"
	StatusReady               = "READY"
	StatusError               = "ERROR"
	StatusUnreachable         = "UNREACHABLE"
)

type AutoscalerConfig struct {
	Enabled                   bool    `json:"enabled"`
	UpperThreshold            float64 `json:"upperThreshold"`
	LowerThreshold            float64 `json:"lowerThreshold"`
	SampleIntervalSeconds     int     `json:"sampleIntervalSeconds"`
	EvaluationIntervalSeconds int     `json:"evaluationIntervalSeconds"`
}

type Server struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	VMName      string    `json:"vmName"`
	IP          string    `json:"ip"`
	Status      string    `json:"status"`
	AutoCreated bool      `json:"autoCreated"`
	CreatedAt   time.Time `json:"createdAt"`
	CPUHistory  []float64 `json:"-"`
}

type LoadBalancer struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	VMName             string   `json:"vmName"`
	IP                 string   `json:"ip"`
	Status             string   `json:"status"`
	BinaryOriginalName string   `json:"binaryOriginalName"`
	LocalBinaryPath    string   `json:"localBinaryPath"`
	ServiceName        string   `json:"serviceName"`
	ServicePort        int      `json:"servicePort"`
	Servers            []Server `json:"servers"`
}

type EventEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
}

type AppConfig struct {
	SSHKeyPath      string           `json:"sshKeyPath"`
	BaseVMName      string           `json:"baseVMName"`
	BalancerCounter int              `json:"balancerCounter"`
	ServerCounter   int              `json:"serverCounter"`
	Autoscaler      AutoscalerConfig `json:"autoscaler"`
	LoadBalancers   []LoadBalancer   `json:"loadbalancers"`
	EventLog        []EventEntry     `json:"eventLog"`
}

var (
	cfg               *AppConfig
	configMu          sync.RWMutex
	cloneMu           sync.Mutex
	scalingInProgress bool
	scalingMu         sync.Mutex
	configPath        = "config.json"
)

func LoadConfig(path string) error {
	if path == "" {
		path = "config.json"
	}
	configPath = path

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			defaultCfg := &AppConfig{
				SSHKeyPath:      "C:\\Users\\Mary\\.ssh\\id_rsa",
				BaseVMName:      "VMBase",
				BalancerCounter: 1,
				ServerCounter:   1,
				Autoscaler: AutoscalerConfig{
					Enabled:                   true,
					UpperThreshold:            80,
					LowerThreshold:            20,
					SampleIntervalSeconds:     10,
					EvaluationIntervalSeconds: 60,
				},
				LoadBalancers: []LoadBalancer{},
				EventLog:      []EventEntry{},
			}

			configMu.Lock()
			cfg = defaultCfg
			configMu.Unlock()

			return SaveConfig(path)
		}
		return err
	}

	var loaded AppConfig
	if err := json.Unmarshal(data, &loaded); err != nil {
		return err
	}

	if loaded.SSHKeyPath == "" {
		loaded.SSHKeyPath = "C:\\Users\\Mary\\.ssh\\id_rsa"
	}
	if loaded.BaseVMName == "" {
		loaded.BaseVMName = "VMBase"
	}
	if loaded.BalancerCounter < 1 {
		loaded.BalancerCounter = 1
	}
	if loaded.ServerCounter < 1 {
		loaded.ServerCounter = 1
	}
	if loaded.LoadBalancers == nil {
		loaded.LoadBalancers = []LoadBalancer{}
	}
	if loaded.EventLog == nil {
		loaded.EventLog = []EventEntry{}
	}

	if loaded.Autoscaler.SampleIntervalSeconds <= 0 {
		loaded.Autoscaler.SampleIntervalSeconds = 10
	}
	if loaded.Autoscaler.EvaluationIntervalSeconds <= 0 {
		loaded.Autoscaler.EvaluationIntervalSeconds = 60
	}
	if loaded.Autoscaler.UpperThreshold == 0 {
		loaded.Autoscaler.UpperThreshold = 80
	}
	if loaded.Autoscaler.LowerThreshold == 0 {
		loaded.Autoscaler.LowerThreshold = 20
	}

	configMu.Lock()
	cfg = &loaded
	configMu.Unlock()

	return nil
}

func SaveConfig(path string) error {
	if path == "" {
		path = configPath
	}

	configMu.RLock()
	if cfg == nil {
		configMu.RUnlock()
		return errors.New("config is not initialized")
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	configMu.RUnlock()
	if err != nil {
		return err
	}

	return os.WriteFile(path, data, 0o644)
}

func GenerateID() string {
	var b [16]byte
	_, err := rand.Read(b[:])
	if err != nil {
		fallback := time.Now().UnixNano()
		return fmt.Sprintf("%08x-%04x-4%03x-a%03x-%012x",
			uint32(fallback),
			uint16(fallback>>32),
			uint16((fallback>>16)&0x0fff),
			uint16(fallback&0x0fff),
			uint64(fallback)&0x0000ffffffffffff,
		)
	}

	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		uint32(b[0])<<24|uint32(b[1])<<16|uint32(b[2])<<8|uint32(b[3]),
		uint16(b[4])<<8|uint16(b[5]),
		uint16(b[6])<<8|uint16(b[7]),
		uint16(b[8])<<8|uint16(b[9]),
		uint64(b[10])<<40|uint64(b[11])<<32|uint64(b[12])<<24|uint64(b[13])<<16|uint64(b[14])<<8|uint64(b[15]),
	)
}
