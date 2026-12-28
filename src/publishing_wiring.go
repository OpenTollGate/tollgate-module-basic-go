package main

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/publishing"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// startPublishingScheduler starts optional coarse aggregate publishing only
// when explicitly enabled with a valid HTTPS endpoint and interval. Disabled
// configs create no goroutine and perform no network I/O.
func startPublishingScheduler(cm *config_manager.ConfigManager) {
	if cm == nil {
		return
	}
	cfg := cm.GetConfig()
	if cfg == nil || !cfg.Publishing.Enabled {
		return
	}
	interval := time.Duration(cfg.Publishing.IntervalSeconds) * time.Second
	sched, err := publishing.NewScheduler(cfg.Publishing, interval, func() publishing.Aggregate {
		return publishing.Aggregate{RouterCount: 1}
	}, (publishing.HTTPSender{}).Send)
	if err != nil {
		mainLogger.WithError(err).Error("Publishing scheduler not started")
		return
	}
	go sched.Run(context.Background())
	mainLogger.WithField("interval", interval).Info("Optional coarse publishing scheduler started")
}
