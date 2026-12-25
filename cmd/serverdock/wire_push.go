package main

import "github.com/Docker-Hunterpedia/serverdock/internal/push"

// wirePush is plan 0047's track E: a person's devices and the alerts' phones.
func wirePush(_ *tracks, d trackDeps) {
	n := &push.Notifier{DB: d.DB, Box: d.Box, Keys: &push.Keys{DB: d.DB, Box: d.Box}, Log: d.Log, PanelHosts: d.PanelHosts,
		Sender: &push.Sender{Policy: d.Outbound, UserAgent: "ServerDock/" + version}}
	if d.Reg != nil {
		push.RegisterActions(d.Reg, n)
	}
	if d.Alerts != nil {
		d.Alerts.SetPhones(n)
	}
}
