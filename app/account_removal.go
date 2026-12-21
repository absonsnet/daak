package app

import (
	"context"
	"strings"

	"github.com/absonsnet/daak/internal/account"
	"github.com/absonsnet/daak/internal/logging"
	"github.com/absonsnet/daak/internal/oauth2"
)

// Account removal secret cleanup (upstream aerion#539 items 16/20).
//
// Deleting the account row cascades to the database copies of its
// secrets (encrypted fallback columns, oauth_tokens metadata, PGP and
// S/MIME rows, linked contact sources), but three kinds of material
// live outside that cascade and must be handled explicitly:
//
//   - OAuth grants at the provider: captured before deletion and
//     revoked best-effort (Google and custom OIDC providers that
//     publish a revocation endpoint; Microsoft offers no per-app
//     revocation endpoint — see oauth2.RevocationURLForProvider).
//   - Keyring entries keyed by row ID rather than account ID: PGP
//     private keys ("pgp:<key row id>:private_key"), S/MIME private
//     keys ("smime:<cert row id>:private_key"), per-extension OAuth
//     slots ("<account>:<client_config>:<kind>") and linked contact
//     source entries ("carddav:<source id>",
//     "contact_source:<source id>:<kind>").
//   - The per-account custom OAuth provider record (client secret).
//
// Everything is scoped to the removed account's own rows. A PGP key
// attached to several accounts has one row (and one keyring entry)
// per account, so deleting the removed account's entry cannot touch
// another account's copy of the same fingerprint.

// capturedGrant is one OAuth grant to revoke once the account row is
// gone. The refresh token is captured before any deletion because
// deletion destroys the only copy.
type capturedGrant struct {
	provider      string
	slot          string // client_config_id, or "contact-source:<id>"
	refreshToken  string
	revocationURL string
	clientID      string
	clientSecret  string
}

// accountSecrets is everything removal must clean up beyond the
// account row cascade, captured while the rows still exist.
type accountSecrets struct {
	grants           []capturedGrant
	oauthSlotIDs     []string
	pgpKeyIDs        []string
	smimeCertIDs     []string
	contactSourceIDs []string
}

// captureAccountSecrets enumerates the account's grants and
// row-keyed secrets. Every lookup is best-effort: a failure to read
// one item is logged and must not stop the removal, because leaving
// the account in place after the user confirmed deletion is worse
// than leaving one secret behind.
func (a *App) captureAccountSecrets(acc *account.Account) *accountSecrets {
	log := logging.WithComponent("app")
	secrets := &accountSecrets{}

	// OAuth grants: mail slot plus every extension slot.
	if slots, err := a.credStore.ListOAuthTokenSlots(acc.ID); err != nil {
		log.Warn().Err(err).Str("account_id", acc.ID).Msg("Failed to list OAuth slots for removal")
	} else {
		for _, slot := range slots {
			secrets.oauthSlotIDs = append(secrets.oauthSlotIDs, slot.ClientConfigID)
			refresh, err := a.credStore.GetOAuthRefreshTokenForClientConfig(acc.ID, slot.ClientConfigID)
			if err != nil || refresh == "" {
				continue
			}
			secrets.grants = append(secrets.grants, a.buildGrant(acc, slot.Provider, slot.ClientConfigID, refresh))
		}
	}

	// Linked contact sources cascade-delete with the account row, but
	// their keyring entries do not. A linked source normally uses the
	// account's own slot tokens (captured above); if it also holds
	// standalone tokens, capture those for revocation too.
	if a.carddavStore != nil {
		if sources, err := a.carddavStore.ListSources(); err != nil {
			log.Warn().Err(err).Str("account_id", acc.ID).Msg("Failed to list contact sources for removal")
		} else {
			for _, src := range sources {
				if src.AccountID == nil || *src.AccountID != acc.ID {
					continue
				}
				secrets.contactSourceIDs = append(secrets.contactSourceIDs, src.ID)
				if tokens, terr := a.credStore.GetContactSourceOAuthTokens(src.ID); terr == nil && tokens.RefreshToken != "" {
					secrets.grants = append(secrets.grants,
						a.buildGrant(acc, tokens.Provider, "contact-source:"+src.ID, tokens.RefreshToken))
				}
			}
		}
	}

	if a.pgpStore != nil {
		if ids, err := a.pgpStore.ListKeyIDs(acc.ID); err != nil {
			log.Warn().Err(err).Str("account_id", acc.ID).Msg("Failed to list PGP keys for removal")
		} else {
			secrets.pgpKeyIDs = ids
		}
	}

	if a.smimeStore != nil {
		if ids, err := a.smimeStore.ListCertificateIDs(acc.ID); err != nil {
			log.Warn().Err(err).Str("account_id", acc.ID).Msg("Failed to list S/MIME certificates for removal")
		} else {
			secrets.smimeCertIDs = ids
		}
	}

	return secrets
}

// buildGrant resolves the revocation endpoint and client credentials
// for one captured grant.
func (a *App) buildGrant(acc *account.Account, provider, slot, refreshToken string) capturedGrant {
	grant := capturedGrant{
		provider:      provider,
		slot:          slot,
		refreshToken:  refreshToken,
		revocationURL: oauth2.RevocationURLForProvider(provider),
	}

	if provider == customOAuthProviderName {
		if cfg, ok, err := a.credStore.GetCustomOAuthProvider(acc.ID); err == nil && ok {
			grant.clientID = cfg.ClientID
			grant.clientSecret = cfg.ClientSecret
			grant.revocationURL = cfg.RevocationEndpoint
			if grant.revocationURL == "" {
				// Records stored before the endpoint was captured:
				// re-run discovery against the authorization
				// endpoint's origin, trusted only when the
				// document's token endpoint matches the stored one.
				ctx, cancel := context.WithTimeout(context.Background(), oauth2.RevocationTimeout)
				grant.revocationURL = oauth2.DiscoverRevocationEndpoint(ctx, cfg.AuthURL, cfg.TokenURL)
				cancel()
			}
		}
		return grant
	}

	// Shipped providers: client credentials for the slot (user
	// override, alias or shipped), falling back to the provider
	// config's credentials.
	if creds, ok := oauth2.ClientConfigForID(slot); ok {
		grant.clientID = creds.ClientID
		grant.clientSecret = creds.ClientSecret
	} else if cfg, err := oauth2.GetProviderForClientConfig(slot); err == nil {
		grant.clientID = cfg.ClientID
		grant.clientSecret = cfg.ClientSecret
	}
	return grant
}

// grantSharedWithRemainingAccount reports whether another account
// that is staying behind holds the same provider grant (same email
// address on the same provider family). Revoking would kill that
// account's access too, so removal skips revocation in that case and
// only deletes the removed account's stored tokens. A shared mailbox
// is the same shape — its tokens are a copy of the primary account's
// — and is handled by the caller checking SharedMailboxParentID.
func (a *App) grantSharedWithRemainingAccount(acc *account.Account, removing map[string]bool) bool {
	provider, err := a.credStore.GetOAuthProvider(acc.ID)
	if err != nil || provider == "" {
		return false
	}
	accounts, err := a.accountStore.List()
	if err != nil {
		return false
	}
	for _, other := range accounts {
		if other.ID == acc.ID || removing[other.ID] {
			continue
		}
		if !strings.EqualFold(other.Email, acc.Email) {
			continue
		}
		otherProvider, err := a.credStore.GetOAuthProvider(other.ID)
		if err == nil && otherProvider == provider {
			return true
		}
	}
	return false
}

// revokeCapturedGrants revokes each captured grant best-effort.
// Failures (offline, provider error, timeout) are logged and never
// block removal or the local secret deletion that follows. Grants
// with no revocation endpoint (Microsoft) and duplicate refresh
// tokens (the same grant stored under two slots) are skipped.
func (a *App) revokeCapturedGrants(acc *account.Account, grants []capturedGrant) {
	log := logging.WithComponent("app")
	seen := map[string]bool{}
	for _, grant := range grants {
		if grant.revocationURL == "" {
			log.Info().
				Str("account_id", acc.ID).
				Str("provider", grant.provider).
				Str("slot", grant.slot).
				Msg("Provider offers no revocation endpoint; stored tokens deleted locally only")
			continue
		}
		if seen[grant.refreshToken] {
			continue
		}
		seen[grant.refreshToken] = true

		ctx, cancel := context.WithTimeout(context.Background(), oauth2.RevocationTimeout)
		err := oauth2.RevokeToken(ctx, nil, grant.revocationURL, grant.refreshToken, grant.clientID, grant.clientSecret)
		cancel()
		if err != nil {
			log.Warn().Err(err).
				Str("account_id", acc.ID).
				Str("provider", grant.provider).
				Str("slot", grant.slot).
				Msg("Failed to revoke OAuth grant during account removal; deleting stored tokens anyway")
			continue
		}
		log.Info().
			Str("account_id", acc.ID).
			Str("provider", grant.provider).
			Str("slot", grant.slot).
			Msg("OAuth grant revoked during account removal")
	}
}

// deleteCapturedSecrets removes the row-keyed keyring entries and the
// account's credential-store entries. Called after the account row
// is deleted, and run even when revocation failed.
func (a *App) deleteCapturedSecrets(acc *account.Account, secrets *accountSecrets) {
	log := logging.WithComponent("app")

	for _, keyID := range secrets.pgpKeyIDs {
		if err := a.credStore.DeletePGPPrivateKey(keyID); err != nil {
			log.Warn().Err(err).Str("account_id", acc.ID).Str("key_id", keyID).
				Msg("Failed to delete PGP private key during account removal")
		}
	}
	for _, certID := range secrets.smimeCertIDs {
		if err := a.credStore.DeleteSMIMEPrivateKey(certID); err != nil {
			log.Warn().Err(err).Str("account_id", acc.ID).Str("cert_id", certID).
				Msg("Failed to delete S/MIME private key during account removal")
		}
	}
	for _, sourceID := range secrets.contactSourceIDs {
		_ = a.credStore.DeleteCardDAVPassword(sourceID)
		_ = a.credStore.DeleteContactSourceOAuthTokens(sourceID)
	}

	// Per-extension slot keyring entries, by captured slot ID: the
	// oauth_tokens rows that named them cascade-deleted with the
	// account row, so they can no longer be enumerated from the DB.
	for _, slotID := range secrets.oauthSlotIDs {
		_ = a.credStore.DeleteOAuthTokensForClientConfig(acc.ID, slotID)
	}

	// Passwords, SMTP password, legacy OAuth entries and the custom
	// provider record.
	if err := a.credStore.DeleteAllCredentials(acc.ID); err != nil {
		log.Warn().Err(err).Str("account_id", acc.ID).Msg("Failed to delete credentials")
	}
}
