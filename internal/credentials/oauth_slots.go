package credentials

import "fmt"

// OAuthTokenSlot identifies one stored OAuth grant for an account: the
// mail slot plus any per-extension slots (contacts, calendar, ...).
type OAuthTokenSlot struct {
	ClientConfigID string
	Provider       string
}

// ListOAuthTokenSlots returns every OAuth grant slot stored for an
// account. Account removal uses it to capture each grant's refresh
// token for revocation before the rows (and tokens) are deleted.
func (s *Store) ListOAuthTokenSlots(accountID string) ([]OAuthTokenSlot, error) {
	rows, err := s.db.Query(
		"SELECT client_config_id, provider FROM oauth_tokens WHERE account_id = ? ORDER BY client_config_id",
		accountID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list OAuth token slots: %w", err)
	}
	defer rows.Close()

	var slots []OAuthTokenSlot
	for rows.Next() {
		var slot OAuthTokenSlot
		if err := rows.Scan(&slot.ClientConfigID, &slot.Provider); err != nil {
			return nil, fmt.Errorf("failed to scan OAuth token slot: %w", err)
		}
		slots = append(slots, slot)
	}
	return slots, rows.Err()
}

// GetOAuthRefreshTokenForClientConfig returns just the refresh token
// for one (account, client_config) slot, honouring the legacy mail
// storage for mail slots. Account removal captures refresh tokens for
// revocation with this instead of GetOAuthTokensForClientConfig so a
// missing or unreadable access token cannot stop the grant being
// revoked.
func (s *Store) GetOAuthRefreshTokenForClientConfig(accountID, clientConfigID string) (string, error) {
	return s.getOAuthRefreshTokenForClientConfig(accountID, clientConfigID)
}
