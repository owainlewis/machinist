package tickets

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
)

// Once enrolled, removing the definition must never silently reinstate
// ordinary auto-merge for a PR already under supervision.
var deliverySchema = []string{
	`CREATE TABLE IF NOT EXISTS delivery_repositories (
 repo TEXT PRIMARY KEY, name TEXT NOT NULL REFERENCES workstreams(name))`,
	`CREATE TABLE IF NOT EXISTS workstream_delivery (
 repo TEXT NOT NULL, number INTEGER NOT NULL, head TEXT NOT NULL, action TEXT NOT NULL, name TEXT NOT NULL REFERENCES workstreams(name),
 ticket TEXT NOT NULL, actor TEXT NOT NULL, approved INTEGER NOT NULL, created TEXT NOT NULL,
 result TEXT NOT NULL DEFAULT '', landed TEXT NOT NULL DEFAULT '', PRIMARY KEY(repo,number,head,action))`,
	`CREATE INDEX IF NOT EXISTS delivery_history ON workstream_delivery(name,created)`,
}

type Delivery struct {
	Number   int    `json:"number"`
	Head     string `json:"head"`
	Action   string `json:"action"`
	Ticket   string `json:"ticket"`
	Actor    string `json:"actor"`
	Approved bool   `json:"approved"`
	Result   string `json:"result,omitempty"`
	Landed   string `json:"landed,omitempty"`
}

func (s *Store) DeliveryOwner(ctx context.Context, repo string) (string, error) {
	var name string
	err := s.q().QueryRowContext(ctx, "SELECT name FROM delivery_repositories WHERE repo=?", strings.ToLower(repo)).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

func (s *Store) CheckDelivery(ctx context.Context, w config.Workstream) error {
	var found int
	err := s.q().QueryRowContext(ctx, `SELECT 1 FROM workstreams WHERE name=? AND revision=? AND paused=0 AND last_error='' AND last_success<>'' AND last_success>?`, w.Name, w.Revision(), stamp(s.now().Add(-w.Every-ScanTimeout))).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStreamChanged
	}
	return err
}

type DeliveryRequest struct {
	Stream config.Workstream
	Delivery
}

var ErrDeliveryHeld = errors.New("Project Maintainer held this action for review")

// Lock the stream before the job, in the same order as pause and reload.
func (s *Store) lockDelivery(ctx context.Context, q querier, d DeliveryRequest) error {
	w := d.Stream
	if w.Mode != "maintain" || d.Head == "" || d.Actor == "" || d.Number <= 0 || d.Ticket == "" ||
		!(d.Action == "repair" && w.Delivery.Repair || d.Action == "merge" && w.Delivery.Merge) {
		return ErrDeliveryHeld
	}
	result, err := q.ExecContext(ctx, `UPDATE workstreams SET paused=paused WHERE name=? AND revision=? AND paused=0 AND last_error='' AND last_success<>'' AND last_success>?`, w.Name, w.Revision(), stamp(s.now().Add(-w.Every-ScanTimeout)))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrStreamChanged
	}
	return nil
}

func (s *Store) reserveDelivery(ctx context.Context, q querier, d DeliveryRequest, t Ticket, now time.Time) error {
	w := d.Stream
	if d.Ticket != t.ID || d.Number != t.PRNumber || !strings.EqualFold(w.Repo, t.Repo) || t.State != StatePRReady || t.PRState != PROpen || t.Shipping == "" {
		return ErrDeliveryHeld
	}
	if d.Action == "repair" {
		var active, recent int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM workstream_delivery d JOIN tickets t ON t.id=d.ticket WHERE d.name=? AND d.action='repair' AND t.state IN ('working','waiting')`, w.Name).Scan(&active); err != nil {
			return err
		}
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM workstream_delivery WHERE name=? AND action='repair' AND created>?`, w.Name, stamp(now.Add(-time.Hour))).Scan(&recent); err != nil {
			return err
		}
		if active >= MaxInvestigations || recent >= HourlyInvestigations {
			return ErrDeliveryHeld
		}
	}
	approved := 0
	if d.Approved {
		approved = 1
	}
	result, err := q.ExecContext(ctx, `INSERT INTO workstream_delivery(repo,number,head,action,name,ticket,actor,approved,created) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, strings.ToLower(w.Repo), d.Number, d.Head, d.Action, w.Name, d.Ticket, d.Actor, approved, stamp(now))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrDeliveryHeld
	}
	if _, err := q.ExecContext(ctx, "UPDATE workstreams SET sequence=sequence+1 WHERE name=?", w.Name); err != nil {
		return err
	}
	return streamEvent(ctx, q, w, StreamEvent{At: now, Kind: "delivery_" + d.Action, Delivery: &d.Delivery})
}

func (s *Store) ReserveMerge(ctx context.Context, d DeliveryRequest, listed Ticket) error {
	return s.inTx(ctx, func(q querier) error {
		if d.Action != "merge" {
			return ErrDeliveryHeld
		}
		if err := s.lockDelivery(ctx, q, d); err != nil {
			return err
		}
		current, err := s.loadTicketForUpdate(ctx, q, listed.ID)
		if err != nil {
			return err
		}
		if current.Shipping != listed.Shipping || !sameTime(current.PRStateAt, listed.PRStateAt) {
			return ErrDeliveryHeld
		}
		return s.reserveDelivery(ctx, q, d, current, s.now())
	})
}

func (s *Store) PendingMerges(ctx context.Context, w config.Workstream) ([]Delivery, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT number,head,ticket,actor,approved FROM workstream_delivery WHERE name=? AND action='merge' AND result='' AND created<? ORDER BY created LIMIT 10`, w.Name, stamp(s.now().Add(-2*time.Minute)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []Delivery
	for rows.Next() {
		d := Delivery{Action: "merge"}
		var approved int
		if err := rows.Scan(&d.Number, &d.Head, &d.Ticket, &d.Actor, &approved); err != nil {
			return nil, err
		}
		d.Approved = approved != 0
		pending = append(pending, d)
	}
	return pending, rows.Err()
}

// Confirm only observed results. No retry can submit a second merge for this
// PR head, including after an ambiguous response or a controller restart.
func (s *Store) SettleMerge(ctx context.Context, w config.Workstream, d Delivery) error {
	return s.inTx(ctx, func(q querier) error {
		result, err := q.ExecContext(ctx, `UPDATE workstreams SET sequence=sequence+1 WHERE name=? AND revision=? AND paused=0`, w.Name, w.Revision())
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrStreamChanged
		}
		result, err = q.ExecContext(ctx, `UPDATE workstream_delivery SET result=?,landed=? WHERE name=? AND number=? AND head=? AND action='merge' AND result=''`, d.Result, d.Landed, w.Name, d.Number, d.Head)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrDeliveryHeld
		}
		return streamEvent(ctx, q, w, StreamEvent{At: s.now(), Kind: "delivery_" + d.Result, Delivery: &d})
	})
}

// Only cancel a job whose latest instructions still belong to the repair.
// A subsequent human rerun belongs to the operator.
func (s *Store) cancelRepairs(ctx context.Context, q querier, name string) error {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT d.ticket FROM workstream_delivery d JOIN tickets t ON d.ticket=t.id
 WHERE d.name=? AND d.action='repair' AND t.state IN ('working','waiting')
 AND EXISTS(SELECT 1 FROM ticket_entries e WHERE e.ticket_id=d.ticket AND e.kind=? AND e.created_at=d.created AND NOT EXISTS(
 SELECT 1 FROM ticket_entries later WHERE later.ticket_id=e.ticket_id AND later.id>e.id AND later.kind IN (?,?,?,?))) ORDER BY d.ticket`, name, EntryCI, EntryCI, EntryRequest, EntryComment, EntryReview)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		t, err := s.loadTicketForUpdate(ctx, q, id)
		if err != nil {
			return err
		}
		if t.State == StateWorking || t.State == StateWaiting {
			if err = s.cancelTicket(ctx, q, t, "Project Maintainer (delivery paused)"); err != nil {
				return err
			}
		}
	}
	return nil
}
