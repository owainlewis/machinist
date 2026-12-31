package tickets

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/owainlewis/machinist/internal/githubauth"
)

// ErrPayloadConflict means a source key or active issue already identifies different work.
var ErrPayloadConflict = errors.New("intake key already used with a different payload")

type intakeIdentity struct{ key, alias, digest string }

func workKey(r NewTicket) string {
	if r.IssueNumber > 0 {
		return fmt.Sprintf("github:%s#%d", strings.ToLower(r.Repo), r.IssueNumber)
	}
	key := strings.TrimSpace(strings.TrimPrefix(r.SourceKey, r.Source+":"))
	if r.Source == "linear" || r.Source == "github" {
		key = r.SourceKey
	}
	kind, ref, ok := strings.Cut(strings.ToLower(key), ":")
	ref = strings.TrimSpace(ref)
	if !ok || ref == "" || strings.ContainsAny(ref, " \t\r\n:") {
		return ""
	}
	switch kind {
	case "linear":
		return "linear:" + ref
	case "github":
		repo, number, _ := strings.Cut(ref, "#")
		n, err := strconv.Atoi(number)
		if err == nil && n > 0 && githubauth.ValidRepositoryName(repo) {
			return fmt.Sprintf("github:%s#%d", repo, n)
		}
	}
	return ""
}

func identityFor(r NewTicket, vars string, runsOn []string) intakeIdentity {
	id := intakeIdentity{key: workKey(r)}
	if r.Source == "linear" && r.LinearIdentifier != "" {
		id.alias = "linear:" + strings.ToLower(strings.TrimSpace(r.LinearIdentifier))
	}
	// encodeVars uses sorted JSON map keys and treats nil and empty maps alike.
	// The source, request ID and caller are not part of the job payload.
	prompt := strings.TrimSpace(strings.ReplaceAll(r.Body, "\r\n", "\n"))
	if r.Source == "api" && r.IssueNumber == 0 {
		prompt = strings.TrimSpace(r.Title) + "\n\n" + prompt
	}
	labels := slices.Clone(runsOn)
	slices.Sort(labels)
	data, _ := json.Marshal([]string{strings.ToLower(r.Repo), r.BaseBranch, r.Agent, prompt, vars, r.Harness, r.Model, strings.Join(labels, ",")})
	id.digest = fmt.Sprintf("%x", sha256.Sum256(data))
	return id
}

func (id intakeIdentity) match(existing Ticket) (Ticket, error) {
	if existing.PayloadDigest != "" && existing.PayloadDigest != id.digest {
		return Ticket{}, ErrPayloadConflict
	}
	return existing, nil
}

// A Linear assignment is the trusted link between an immutable issue ID and
// its human identifier. Serialize both spellings while recording that link.
// SQLite already serializes writes on the store's single connection.
func (s *Store) lockLinearKeys(ctx context.Context, tx querier, id intakeIdentity) error {
	if s.dialect != dialectPostgres || !strings.HasPrefix(id.key, "linear:") {
		return nil
	}
	keys := []string{id.key, id.alias}
	slices.Sort(keys)
	for _, key := range keys {
		if key != "" {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, key); err != nil {
				return err
			}
		}
	}
	return nil
}

// Alias entries use the existing source-key constraint. They never become
// runner input. Only an authorized tracker assignment can enable writeback.
func (s *Store) recordAliases(ctx context.Context, tx querier, r NewTicket, id intakeIdentity, ticketID string, created bool) error {
	if id.key == "" {
		return nil
	}
	if !created {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ticket_entries(ticket_id,kind,author,body,source_key,created_at) VALUES(?,'alias',?,'',?,?) ON CONFLICT(source_key) DO NOTHING`, ticketID, r.Source, r.SourceKey, stamp(s.now())); err != nil {
			return err
		}
	}
	if id.alias != "" && id.alias != id.key {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ticket_entries(ticket_id,kind,author,body,source_key,created_at) VALUES(?,'alias','','',?,?) ON CONFLICT(source_key) DO NOTHING`, ticketID, "identifier:"+id.alias, stamp(s.now())); err != nil {
			return err
		}
	}
	return nil
}

// IssueSnapshot reuses the stored prompt when retrying an issue-number
// assignment. The caller supplied no prompt, so an edit on GitHub should
// not change the retry. CreateTicket still validates the rest of the payload.
func (s *Store) IssueSnapshot(ctx context.Context, r NewTicket) (string, string, error) {
	existing, err := s.TicketBySourceKey(ctx, r.SourceKey)
	if errors.Is(err, ErrNotFound) {
		existing, err = scanTicket(s.q().QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE (work_key=? OR (repo=? AND issue_number=?)) AND state IN ('working','waiting','needs_you','pr_ready','verifying')`, workKey(r), r.Repo, r.IssueNumber))
	}
	if err != nil {
		return "", "", err
	}
	if existing.PayloadDigest != "" && existing.WorkKey != workKey(r) {
		return "", "", ErrPayloadConflict
	}
	var prompt string
	err = s.q().QueryRowContext(ctx, `SELECT body FROM ticket_entries WHERE ticket_id=? AND kind=?`, existing.ID, EntryRequest).Scan(&prompt)
	return existing.Title, prompt, err
}
