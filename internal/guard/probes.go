package guard

import "slices"

// probePack are paths that scanners ask for and no visitor does, lower case. Each matches
// itself and what is below it; an app that serves one switches it off.
var probePack = []string{
	"/.env", "/.env.local", "/.env.production", "/.env.backup", "/.git/config", "/.git/head", "/.git/index",
	"/.aws/credentials", "/.ssh/id_rsa", "/id_rsa", "/.ds_store", "/.vscode/sftp.json", "/.svn/entries",
	"/wp-login.php", "/xmlrpc.php", "/wp-admin/setup-config.php", "/wp-config.php", "/wp-config.php.bak",
	"/wp-includes/wlwmanifest.xml", "/phpmyadmin", "/pma", "/phpinfo.php", "/vendor/phpunit",
	"/cgi-bin", "/boaform", "/hnap1", "/solr/admin", "/actuator/env", "/server-status",
	"/owa/auth/logon.aspx", "/backup.sql", "/dump.sql",
}

// ProbePaths are the pack's paths, for the screen that switches them off.
func ProbePaths() []string { return slices.Clone(probePack) }

// toolAgents are the user agents of tools, lower case, refused on sensitive paths.
var toolAgents = []string{"curl/", "wget/", "python-requests", "python-urllib", "go-http-client", "libwww-perl", "sqlmap", "nikto", "nmap", "masscan", "zgrab", "nuclei", "hydra", "scrapy"}
