package main

import (
	"sync"
	"time"
)

var (
	eventChan = make(chan EventEntry, 100)

	subscribers   []chan EventEntry
	subscribersMu sync.Mutex
)

func init() {
	go eventDispatcher()
}

func eventDispatcher() {
	for event := range eventChan {
		subscribersMu.Lock()
		for _, ch := range subscribers {
			select {
			case ch <- event:
			default:
			}
		}
		subscribersMu.Unlock()
	}
}

func LogEvent(level, message string) {
	entry := EventEntry{
		Timestamp: time.Now(),
		Level:     level,
		Message:   message,
	}

	configMu.Lock()
	if cfg != nil {
		cfg.EventLog = append(cfg.EventLog, entry)
		if len(cfg.EventLog) > 50 {
			cfg.EventLog = cfg.EventLog[len(cfg.EventLog)-50:]
		}
	}
	configMu.Unlock()

	_ = SaveConfig(configPath)

	select {
	case eventChan <- entry:
	default:
		select {
		case <-eventChan:
		default:
		}
		select {
		case eventChan <- entry:
		default:
		}
	}
}

func SubscribeSSE() chan EventEntry {
	ch := make(chan EventEntry, 20)
	subscribersMu.Lock()
	subscribers = append(subscribers, ch)
	subscribersMu.Unlock()
	return ch
}

func UnsubscribeSSE(ch chan EventEntry) {
	subscribersMu.Lock()
	defer subscribersMu.Unlock()

	for i, sub := range subscribers {
		if sub == ch {
			subscribers = append(subscribers[:i], subscribers[i+1:]...)
			close(sub)
			return
		}
	}
}

func LogInfo(msg string) {
	LogEvent("INFO", msg)
}

func LogWarn(msg string) {
	LogEvent("WARN", msg)
}

func LogError(msg string) {
	LogEvent("ERROR", msg)
}
