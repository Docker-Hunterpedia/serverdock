package main

import (
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
)

// This server's agent answers the adoption's read, and only with a rule to judge folders by.
func TestThisServersAgentReadsForAnAdoption(t *testing.T) {
	for _, folder := range []func(string) (string, error){nil, func(s string) (string, error) { return s, nil }} {
		docker := dockerapi.New("/nonexistent")
		ops, err := localOps(docker, "0123456789abcdef0123456789abcdef", t.TempDir(), false, false, nil, nil, nil, nil, nil, targets.Dirs{}, nil, nil, netip.Prefix{}, nil, nil, nil, folder, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range []string{agent.OpAdoptRead, agent.OpAdoptPolicy, agent.OpAdoptStop, agent.OpAdoptStart, agent.OpAdoptCopy, agent.OpAdoptFile, agent.OpOldValues, agent.OpOldLook, agent.OpOldRecords} {
			if _, has := ops[op]; has != (folder != nil) {
				t.Errorf("%s served: %v with a folder rule %v", op, has, folder != nil)
			}
		}
		// The full table: every op that no enrolled server serves (agentops.PanelOps and
		// the server's own packages).
		for _, sp := range agent.Specs() {
			if sp.RemoteOK || sp.EnrolledOK || sp.Name == agent.OpLogs || (folder == nil && (strings.HasPrefix(sp.Name, "adopt_") || strings.HasPrefix(sp.Name, "old_"))) {
				continue
			}
			if ops[sp.Name] == nil {
				t.Errorf("this server's agent has no handler for %s", sp.Name)
			}
		}
	}
}
