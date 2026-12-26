package main

import (
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// An app that starts while its database is still setting up often exits, and ServerDock
// counts that exit as a failed deployment. So a database has a health check, and whoever
// uses it waits for it.

// databaseKind is "postgres", "mysql" or "mongo" for the image of a database server, else
// "". The last part of the image's name decides.
func databaseKind(image string) string {
	image, _, _ = strings.Cut(image, "@")
	name := image[strings.LastIndexByte(image, '/')+1:]
	name, _, _ = strings.Cut(name, ":")
	switch name {
	case "postgres", "postgis", "pgvector", "timescaledb":
		return "postgres"
	case "mysql", "mysql-server", "percona-server", "mariadb":
		return "mysql"
	case "mongo", "mongodb", "percona-server-mongodb":
		return "mongo"
	}
	return ""
}

// probes ask a database whether it takes connections over the network. The server that
// sets a database up does not: PostgreSQL, MySQL and MariaDB answer on their socket only
// then, and MongoDB on 127.0.0.1 only, so MongoDB is asked at the container's own name.
// "ping" succeeds for a server that answers, also where it refuses the sign-in.
var probes = map[string]string{
	"postgres": `pg_isready -h 127.0.0.1 -U "$${POSTGRES_USER:-postgres}" -d "$${POSTGRES_DB:-$${POSTGRES_USER:-postgres}}"`,
	"mysql":    `MYSQL_PWD="$${MARIADB_ROOT_PASSWORD:-$$MYSQL_ROOT_PASSWORD}" $$(command -v mariadb-admin || command -v mysqladmin) ping -h 127.0.0.1 -uroot`,
	"mongo":    `$$(command -v mongosh || command -v mongo) --quiet --host "$$(hostname)" --eval "db.adminCommand('ping').ok"`,
}

// merged is a key of a service, also where a "<<" brings it in.
func merged(n *yaml.Node, key string) *yaml.Node {
	if got := mapGet(n, key); got != nil {
		return got
	}
	from := mapGet(n, "<<")
	if from == nil {
		return nil
	}
	if from.Kind != yaml.SequenceNode {
		return merged(from, key)
	}
	for _, x := range from.Content {
		if got := merged(x, key); got != nil {
			return got
		}
	}
	return nil
}

// dependencies is a service's depends_on as names and what is asked of each, in a mapping
// of its own: the file may share the old one between services.
func dependencies(service *yaml.Node) *yaml.Node {
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	on := merged(service, "depends_on")
	if on == nil {
		return out
	}
	switch on.Kind {
	case yaml.MappingNode:
		out.Content = slices.Clone(on.Content)
	case yaml.SequenceNode:
		for _, x := range on.Content {
			mapSet(out, resolve(x).Value, condition("service_started"))
		}
	}
	return out
}

func condition(c string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	mapSet(n, "condition", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: c})
	return n
}

// healthChecked is whether a service says how its health is asked.
func healthChecked(service *yaml.Node) bool {
	check := merged(service, "healthcheck")
	if check == nil {
		return false
	}
	if off := mapGet(check, "disable"); off != nil && off.Value == "true" {
		return false
	}
	test := mapGet(check, "test")
	return test == nil || !(test.Value == "NONE" || len(test.Content) > 0 && test.Content[0].Value == "NONE")
}

// names is whether a text of the service's environment or command has the name in it.
func names(service *yaml.Node, name string) bool {
	word := regexp.MustCompile(`(^|[^A-Za-z0-9_.-])` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_.-])`)
	var has func(*yaml.Node) bool
	has = func(n *yaml.Node) bool {
		n = resolve(n)
		if n == nil {
			return false
		}
		if n.Kind == yaml.ScalarNode {
			return word.MatchString(n.Value)
		}
		return slices.ContainsFunc(n.Content, has)
	}
	if env := envPairs(service, false); env != nil {
		for i := 1; i < len(env.Content); i += 2 {
			if has(env.Content[i]) {
				return true
			}
		}
	}
	return has(merged(service, "command")) || has(merged(service, "entrypoint"))
}

// waitForDatabases gives a database without a health check one, and makes each service
// that uses a database wait until it is healthy.
func waitForDatabases(services *yaml.Node) {
	byName := map[string]*yaml.Node{}
	for i := 0; i+1 < len(services.Content); i += 2 {
		byName[services.Content[i].Value] = resolve(services.Content[i+1])
	}
	var reaches func(from, to string, seen map[string]bool) bool
	reaches = func(from, to string, seen map[string]bool) bool {
		if from == to {
			return true
		}
		if seen[from] || byName[from] == nil {
			return false
		}
		seen[from] = true
		on := dependencies(byName[from])
		for i := 0; i < len(on.Content); i += 2 {
			if reaches(on.Content[i].Value, to, seen) {
				return true
			}
		}
		return false
	}
	for i := 0; i+1 < len(services.Content); i += 2 {
		database, d := services.Content[i].Value, byName[services.Content[i].Value]
		image := merged(d, "image")
		if image == nil {
			continue
		}
		kind := databaseKind(image.Value)
		if kind == "" {
			continue
		}
		if !healthChecked(d) {
			check := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			mapSet(check, "test", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{quoted("CMD-SHELL"), quoted(probes[kind])}})
			for _, kv := range [][3]string{{"interval", "10s", "!!str"}, {"timeout", "5s", "!!str"}, {"retries", "10", "!!int"}, {"start_period", "60s", "!!str"}} {
				mapSet(check, kv[0], &yaml.Node{Kind: yaml.ScalarNode, Tag: kv[2], Value: kv[1]})
			}
			mapSet(d, "healthcheck", check)
		}
		for j := 0; j+1 < len(services.Content); j += 2 {
			name := services.Content[j].Value
			s := byName[name]
			if name == database {
				continue
			}
			on := dependencies(s)
			has := mapGet(on, database)
			if has == nil && (!names(s, database) || reaches(database, name, map[string]bool{})) {
				continue
			}
			if c := mapGet(has, "condition"); c != nil && c.Value != "service_started" {
				continue // it waits for more already
			}
			mapSet(on, database, condition("service_healthy"))
			mapSet(s, "depends_on", on)
		}
	}
}
