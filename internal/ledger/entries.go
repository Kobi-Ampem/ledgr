package ledger

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

type Entry struct {
	ID            int64     `json:"id"`
	TransactionID string    `json:"transaction_id"`
	AmountMinor   int64     `json:"amount_minor"` // negative: money out of the account
	CreatedAt     time.Time `json:"created_at"`
}

type EntryPage struct {
	Entries []Entry `json:"entries"`
	// NextCursor fetches the next (older) page; empty on the last page.
	NextCursor string `json:"next_cursor"`
}

const MaxPage = 200

// Entries lists an account's entries, newest first. The cursor is the id of the last entry
// already seen (keyset pagination): each page is one index range scan however deep the
// client pages, and entries posted meanwhile never shift a page as OFFSET would.
func (s *Store) Entries(ctx context.Context, clientID, accountID, cursor string, limit int) (EntryPage, error) {
	if _, err := s.Account(ctx, clientID, accountID); err != nil {
		return EntryPage{}, err
	}
	if limit <= 0 || limit > MaxPage {
		return EntryPage{}, invalid("limit must be between 1 and %d", MaxPage)
	}
	before := int64(1<<63 - 1)
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n <= 0 {
			return EntryPage{}, invalid("bad cursor")
		}
		before = n
	}
	rows, err := s.pool.Query(ctx, `SELECT id, transaction_id, amount_minor, created_at
		FROM entries WHERE account_id = $1 AND id < $2 ORDER BY id DESC LIMIT $3`,
		accountID, before, limit+1)
	if err != nil {
		return EntryPage{}, err
	}
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
	if err != nil {
		return EntryPage{}, err
	}
	page := EntryPage{Entries: entries}
	if len(entries) > limit { // one extra row tells us another page exists
		page.Entries = entries[:limit]
		page.NextCursor = strconv.FormatInt(entries[limit-1].ID, 10)
	}
	if page.Entries == nil {
		page.Entries = []Entry{}
	}
	return page, nil
}
