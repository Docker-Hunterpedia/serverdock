package main

import "github.com/Docker-Hunterpedia/serverdock/internal/push"

// wirePush is plan 0047's track E: it gives the alerts their phones.
func wirePush(_ *tracks, d trackDeps) {
	if d.Alerts == nil {
		return
	}
	d.Alerts.SetPhones(&push.Notifier{DB: d.DB, Box: d.Box, Keys: &push.Keys{DB: d.DB, Box: d.Box}, Log: d.Log,
		Sender: &push.Sender{Policy: d.Outbound, UserAgent: "ServerDock/" + version}})
}
