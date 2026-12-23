package deploy

import (
	"context"
	"database/sql"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// The records ServerDock writes for the domain actions (plan 0041, track 41-B). Until that
// track fills them, the functions change nothing and the structs add no field.

// dnsAddIn is the DNS part of domains.add.
type dnsAddIn struct{}

func (dnsAddIn) validateDNS() error { return nil }

// removeDNSIn is the DNS part of domains.remove.
type removeDNSIn struct{}

// DomainRemoveIn is the input of domains.remove.
type DomainRemoveIn struct {
	DomainRefIn
	removeDNSIn
}

// dnsDomainOut is the DNS part of one domain's output, and dnsChangeOut of a change's.
type (
	dnsDomainOut struct{}
	dnsChangeOut struct{}
)

// CheckAdd refuses a domains.add whose DNS part cannot be done, before anything is written.
func (s *DNS) CheckAdd(context.Context, DomainAddIn) error { return nil }

// AddedTx queues the record work of a new domain in the transaction that inserts it.
func (s *DNS) AddedTx(context.Context, *sql.Tx, domainstore.Domain, DomainAddIn) error { return nil }

// AfterAdd does that work once the change is applied, and says what happened in out.
func (s *DNS) AfterAdd(context.Context, string, *DomainChangeOut) {}

// BeforeRemoveTx marks the records of a domain that is about to be removed.
func (s *DNS) BeforeRemoveTx(context.Context, *sql.Tx, DomainRemoveIn) error { return nil }

// AfterRemove removes them, and says what happened in out.
func (s *DNS) AfterRemove(context.Context, DomainRemoveIn, *DomainChangeOut) {}

// FillDomains adds the DNS part to domain outputs.
func (s *DNS) FillDomains(context.Context, []DomainOut) error { return nil }

func registerDNSRecordActions(*actions.Registry, *svcDeps) {}

// DNSRecordsTask is the daily retry of record deletions.
func (h *Housekeeping) DNSRecordsTask(context.Context) (string, error) {
	return "", housekeeping.ErrSkipped
}
