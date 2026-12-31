package alerts

import "fmt"

// PanelRecords says that another panel's database was read from the dashboard (plan 0056):
// a session that was stolen would read it too. at identifies the read.
func PanelRecords(at int64) Alert {
	return Alert{Key: fmt.Sprintf("%s:%d", KindPanelRecords, at), Kind: KindPanelRecords, Event: true,
		Title:  "Another panel's database was read",
		Detail: "An administrator read Dokploy's records from the dashboard. Nothing of Dokploy was changed. If nobody here did this, check Activity."}
}
