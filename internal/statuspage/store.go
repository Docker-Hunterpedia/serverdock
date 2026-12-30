package statuspage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var errNotFound = errors.New("statuspage: no such page")

func (s *Service) pages(ctx context.Context) ([]Page, error) {
	rows, err := s.cfg.DB.R.QueryContext(ctx, `SELECT id, title, intro, zone, published, indexable FROM status_pages ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Page
	at := map[int64]int{}
	for rows.Next() {
		var p Page
		if err := rows.Scan(&p.ID, &p.Title, &p.Intro, &p.Zone, &p.Published, &p.Indexable); err != nil {
			return nil, err
		}
		at[p.ID] = len(out)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items, err := s.cfg.DB.R.QueryContext(ctx, `SELECT page_id, check_id, group_name, visitor_name, show_address FROM status_page_checks ORDER BY page_id, position`)
	if err != nil {
		return nil, err
	}
	defer items.Close()
	for items.Next() {
		var page int64
		var it Item
		if err := items.Scan(&page, &it.CheckID, &it.Group, &it.Name, &it.ShowAddress); err != nil {
			return nil, err
		}
		if i, ok := at[page]; ok {
			out[i].Items = append(out[i].Items, it)
		}
	}
	return out, items.Err()
}

func (s *Service) page(ctx context.Context, id int64) (Page, error) {
	pages, err := s.pages(ctx)
	if err != nil {
		return Page{}, err
	}
	for _, p := range pages {
		if p.ID == id {
			return p, nil
		}
	}
	return Page{}, errNotFound
}

// ids reads (owner, check) pairs.
func (s *Service) ids(ctx context.Context, query string, page int64) (map[int64][]int64, error) {
	rows, err := s.cfg.DB.R.QueryContext(ctx, query, page)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]int64{}
	for rows.Next() {
		var owner, check int64
		if err := rows.Scan(&owner, &check); err != nil {
			return nil, err
		}
		out[owner] = append(out[owner], check)
	}
	return out, rows.Err()
}

// incidents of a page, oldest first, each with its messages oldest first.
func (s *Service) incidents(ctx context.Context, page int64) ([]Incident, error) {
	checks, err := s.ids(ctx, `SELECT c.incident_id, c.check_id FROM status_incident_checks c JOIN status_incidents i ON i.id = c.incident_id WHERE i.page_id = ? ORDER BY 1, 2`, page)
	if err != nil {
		return nil, err
	}
	rows, err := s.cfg.DB.R.QueryContext(ctx, `SELECT i.id, i.title, u.stage, u.body, u.at FROM status_incidents i
		JOIN status_incident_updates u ON u.incident_id = i.id WHERE i.page_id = ? ORDER BY i.id, u.id`, page)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		var id, at int64
		var title string
		var u Update
		if err := rows.Scan(&id, &title, &u.Stage, &u.Body, &at); err != nil {
			return nil, err
		}
		u.At = time.Unix(at, 0)
		if len(out) == 0 || out[len(out)-1].ID != id {
			out = append(out, Incident{ID: id, Title: title, Checks: checks[id]})
		}
		out[len(out)-1].Updates = append(out[len(out)-1].Updates, u)
	}
	return out, rows.Err()
}

func (s *Service) maintenance(ctx context.Context, page int64) ([]Maintenance, error) {
	checks, err := s.ids(ctx, `SELECT c.maintenance_id, c.check_id FROM status_maintenance_checks c JOIN status_maintenance m ON m.id = c.maintenance_id WHERE m.page_id = ? ORDER BY 1, 2`, page)
	if err != nil {
		return nil, err
	}
	rows, err := s.cfg.DB.R.QueryContext(ctx, `SELECT id, title, start_at, end_at FROM status_maintenance WHERE page_id = ? ORDER BY start_at, id`, page)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Maintenance
	for rows.Next() {
		var m Maintenance
		var start, end int64
		if err := rows.Scan(&m.ID, &m.Title, &start, &end); err != nil {
			return nil, err
		}
		m.Start, m.End, m.Checks = time.Unix(start, 0), time.Unix(end, 0), checks[m.ID]
		out = append(out, m)
	}
	return out, rows.Err()
}

// tx runs one write.
func (s *Service) tx(ctx context.Context, f func(*sql.Tx) error) error {
	return s.cfg.DB.WriteTx(ctx, f)
}
