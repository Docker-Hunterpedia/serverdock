package main

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// tags is our category of the collection's tags; the first tag that is here decides. Tags
// that say how an app is built or run (postgres, self-hosted, docker) are not here.
var tags = func() map[string]string {
	out := map[string]string{}
	for category, list := range map[string]string{
		"Analytics":     "analytics statistics tracking business-intelligence bi data-visualization reporting web-analytics product-analytics data-analytics insights metrics-analytics telemetry-analytics",
		"Automation":    "automation workflow low-code no-code cron integration integrations scheduler workflows rpa orchestration n8n pipelines etl data-pipeline scraping web-scraping crawler bot bots webhooks webhook iot smart-home home-automation",
		"Communication": "email chat messaging communication notifications newsletter whatsapp forum community discussion social social-media fediverse matrix mail webmail smtp jmap meetings video-conferencing voip sms telegram discord slack support helpdesk customer-support ticketing live-chat comments push broadcasting xmpp mastodon activitypub microblog social-network",
		"Databases":     "database databases sql nosql vector-database graph-database key-value time-series database-management db-admin dbms database-gui cache object-database",
		"Development":   "development developer-tools git scm devops ci cd ci-cd api backend testing error-tracking feature-flag feature-management feature-toggle remote-configuration code ide developer deployment registry paas backend-as-a-service baas headless queue message-queue message-broker debugging sentry documentation-generator json pastebin snippets regex sdk framework programming repository packages artifacts engineering dev-tools container containers docker kubernetes server hosting webhooks-testing mocking api-testing serverless secrets-management",
		"Files":         "storage file-sharing file-manager files file s3 object-storage sync backup upload download downloader webdav cloud-storage ftp torrent archive archiving image-hosting file-management file-transfer sharing p2p",
		"Media":         "media streaming video music audio photos photo gallery ebooks comics books library podcast podcasts jellyfin plex emby images image manga anime movies tv youtube radio reading gaming game games audiobooks media-server photography screenshots image-processing video-processing transcription",
		"Monitoring":    "monitoring observability uptime status-page metrics logs logging alerting apm tracing dashboard dashboards status health-check performance network-monitoring",
		"Productivity":  "productivity notes note-taking markdown documentation knowledge-base knowledge-management wiki tasks task-tracking project-management kanban calendar scheduling booking bookmarks links link-sharing url-shortener rss news feed-reader documents document-management pdf office forms survey surveys finance money budget budgeting accounting invoicing crm sales business inventory erp hr e-commerce ecommerce collaboration diagrams drawing whiteboard organization personal household family recipes food fitness health maps gps gis postgis travel time-tracking time todo habit converter tools utilities utility translation i18n localization signature esignature search subscription expense-tracking management workspace spreadsheet presentations education learning lms marketing seo support-desk",
		"Security":      "security privacy authentication auth identity password password-manager 2fa mfa sso oauth oauth2 oidc encryption vpn firewall secrets iam access-control compliance zero-trust ldap certificates pki antivirus",
		"Websites":      "cms blog website web content-management publishing landing-page portfolio static-site site-builder websites",
		"AI":            "ai llm agents agent chatbot mcp openai-compatible machine-learning ml rag generative-ai artificial-intelligence llms ai-agents chatgpt ollama inference speech-to-text text-to-speech image-generation",
	} {
		for _, t := range strings.Fields(list) {
			out[t] = category
		}
	}
	// Infrastructure that fits no category of ours.
	for _, t := range []string{"server", "hosting", "docker", "containers", "container", "kubernetes"} {
		delete(out, t)
	}
	return out
}()

func category(list []string) string {
	for _, t := range list {
		t = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(t)), " ", "-")
		if c := tags[t]; c != "" {
			return c
		}
	}
	for _, t := range list {
		if c := tags[strings.TrimSuffix(strings.ToLower(t), "s")]; c != "" {
			return c
		}
	}
	return "Other"
}

// repair undoes text that was read as Windows-1252 and written again as UTF-8.
func repair(s string) string {
	if !strings.ContainsAny(s, "ÃÂâð") {
		return s
	}
	cp := map[rune]byte{'€': 0x80, '‚': 0x82, 'ƒ': 0x83, '„': 0x84, '…': 0x85, '†': 0x86, '‡': 0x87, 'ˆ': 0x88, '‰': 0x89, 'Š': 0x8a, '‹': 0x8b, 'Œ': 0x8c,
		'Ž': 0x8e, '‘': 0x91, '’': 0x92, '“': 0x93, '”': 0x94, '•': 0x95, '–': 0x96, '—': 0x97, '˜': 0x98, '™': 0x99, 'š': 0x9a, '›': 0x9b, 'œ': 0x9c, 'ž': 0x9e, 'Ÿ': 0x9f}
	b := make([]byte, 0, len(s))
	for _, r := range s {
		switch c, ok := cp[r]; {
		case ok:
			b = append(b, c)
		case r < 256:
			b = append(b, byte(r))
		default:
			return s
		}
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return s
}

// oneLine is plain text: repaired, without emoji, control characters or Markdown marks.
func oneLine(s string) string {
	s = repair(s)
	s = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`).ReplaceAllString(s, "$1")
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case r == utf8.RuneError || r == '*' || r == '`' || unicode.IsControl(r) || unicode.Is(unicode.So, r) || unicode.Is(unicode.Co, r) || r == 0xfe0f || r == 0x200d:
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

var (
	sentenceEnd = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[.!?]["')]?\s+`) })
	// A clause that only says where else the app can run.
	aside = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)[,;]?\s+(that |which )?((you |one )?can |is )?(be )?(easily |quickly )?(self-hosted|hosted|deployed|installed|run)? ?(on|with|in|using|via|through) Dokploy[^.,;]*`)
	})
)

func sentences(s string) []string {
	var out []string
	for {
		at := sentenceEnd().FindStringIndex(s)
		if at == nil {
			break
		}
		out = append(out, strings.TrimSpace(s[:at[1]]))
		s = s[at[1]:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

const shortest, longest = 12, 160

// words is the line a list shows and, where there is more, the whole text. Nothing about
// Dokploy is kept: this is not Dokploy.
func words(name, text string, list []string) (summary, description string) {
	var kept []string
	for _, s := range sentences(oneLine(text)) {
		if !strings.Contains(strings.ToLower(s), "dokploy") {
			kept = append(kept, s)
		}
	}
	full := strings.Join(kept, " ")
	if len(full) < shortest {
		full = strings.TrimSpace(aside().ReplaceAllString(oneLine(text), ""))
		if strings.Contains(strings.ToLower(full), "dokploy") {
			full = ""
		}
	}
	if len(full) < shortest && len(list) > 0 {
		full = name + ": " + strings.Join(list[:min(len(list), 4)], ", ")
	}
	r := []rune(full)
	if len(r) <= longest {
		return full, ""
	}
	cut := string(r[:longest-1])
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.-–—(") + "…", full
}

// link is an address a page may open, or nothing.
func link(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") || strings.ContainsAny(s, " \"'<>") || len(s) > 300 || strings.Contains(strings.ToLower(s), "dokploy") {
		return ""
	}
	return s
}
