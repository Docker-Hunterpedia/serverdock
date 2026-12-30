package push

import "github.com/Docker-Hunterpedia/serverdock/internal/alerts"

// What a push says appears on a locked phone and passes through Google, Apple, Mozilla
// or Microsoft (encrypted). So it is one fixed sentence per kind of alert, and, only on a
// device that asked for it, a fixed lead with the app's name. Never a log line, an error,
// a domain, an address, a server's or person's name, or the alert's own title or detail.

// text is the sentence of a kind, and the lead before "<project>/<service>" where the
// kind is about an app.
func text(kind string) (sentence, lead string, ok bool) {
	switch kind {
	case alerts.KindDeployFailed:
		return "A deploy failed", "Deploy failed: ", true
	case alerts.KindUnhealthy:
		return "An app is not healthy", "App not healthy: ", true
	case alerts.KindHighMemory:
		return "An app uses much memory", "High memory use: ", true
	case alerts.KindHighCPU:
		return "An app uses much processor time", "High processor use: ", true
	case alerts.KindTaskFailed:
		return "A scheduled task failed", "Task failed: ", true
	case alerts.KindBackupFailed:
		return "A backup failed", "Backup failed: ", true
	case alerts.KindRestoreTestFailed:
		return "A backup could not be restored in a test", "Restore test failed: ", true
	case alerts.KindCertExpiring:
		return "A certificate expires soon", "Certificate expires soon: ", true
	case alerts.KindCleanupFailed:
		return "A cleanup failed", "Cleanup failed: ", true
	case alerts.KindAutoUpdate:
		return "An automatic update needs a look", "Automatic update: ", true
	case alerts.KindAutoUpdatePolicy:
		return "An update setting changed", "Update setting changed: ", true
	case alerts.KindCIDeploy:
		return "A CI job asked for a deploy", "Deploy from CI: ", true
	case alerts.KindDiskLow:
		return "A server is low on disk space", "", true
	case alerts.KindUpdateAvailable:
		return "An update is available", "", true
	case alerts.KindShield:
		return "ShieldDock reports an attack or a change", "", true
	case alerts.KindHostRestart:
		return "After a restart, something did not come back", "", true
	case alerts.KindHostUpdate:
		return "A server update failed", "", true
	case alerts.KindServerOffline:
		return "A server is disconnected", "", true
	case alerts.KindServerInstanceChanged:
		return "A server is not the machine it was", "", true
	case alerts.KindServerCertExpiring:
		return "A server's certificate expires soon", "", true
	case alerts.KindServerTakeover:
		return "Two machines connected as one server", "", true
	case alerts.KindServerOldCert:
		return "A replaced server certificate is still used", "", true
	case alerts.KindUptimeDown:
		return "An address does not answer", "Down: ", true
	case alerts.KindUptimeBack:
		return "An address answers again", "Back: ", true
	case alerts.KindUptimeChecker:
		return "All checks of a server fail", "", true
	case alerts.KindUptimeCertificate:
		return "A certificate that a check sees ends soon", "", true
	case alerts.KindStatusPage:
		return "A status page was not written", "", true
	case alerts.KindServerAccess:
		return "Access to the server changed", "", true
	case alerts.KindPersonJoined:
		return "A person joined", "", true
	case alerts.KindLoginReset:
		return "A login was reset on the server", "", true
	case alerts.KindAdminAdded:
		return "A person became an administrator", "", true
	case alerts.KindDNSTokenFailed:
		return "A DNS token stopped working or ends soon", "", true
	case alerts.KindDNSRevokedServer:
		return "DNS records still point at a removed server", "", true
	case alerts.KindDNS01Refused:
		return "A server's certificate requests are refused", "", true
	case alerts.KindTunnelDown:
		return "A tunnel is not connected", "", true
	case alerts.KindServerCertsUnknown:
		return "A server's certificates could not be checked", "", true
	case alerts.KindDNSRestoreHold:
		return "DNS changes are on hold after a restore", "", true
	case alerts.KindPortRefusals:
		return "A public port refused many connections", "", true
	case alerts.KindPortUnconfirmed:
		return "A public port may still be open", "", true
	case alerts.KindPortOpenedByToken:
		return "An API token opened a port", "", true
	case alerts.KindAdoption:
		return "Adopting an app needs attention", "", true
	case alerts.KindDatabaseAccessClosed:
		return "Outside access to a database was closed", "", true
	case alerts.KindInternalCAEnding:
		return "An internal certificate authority ends soon", "", true
	case alerts.KindInternalCAConfirm:
		return "The internal certificate authority waits for an administrator", "", true
	}
	return "", "", false
}

// members get the kinds about apps, and a reset login (plan 0055: the person it was done to
// has no device left, so everybody else hears of it); administrators get every kind.
func membersGet(kind string) bool {
	switch kind {
	case alerts.KindDeployFailed, alerts.KindUnhealthy, alerts.KindHighMemory, alerts.KindHighCPU, alerts.KindTaskFailed, alerts.KindLoginReset:
		return true
	}
	return false
}
