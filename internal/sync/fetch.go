package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/absonsnet/daak/internal/enrich"
	imapPkg "github.com/absonsnet/daak/internal/imap"
	"github.com/absonsnet/daak/internal/message"
	"github.com/absonsnet/daak/internal/smime"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// ProcessedBody holds the parsed body content and attachments for a message
type ProcessedBody struct {
	MessageID      string
	BodyHTML       string
	BodyText       string
	Snippet        string
	HasAttachments bool
	Attachments    []*message.Attachment // Extracted during parsing (no re-parse needed)
	RawBytes       []byte                // For on-demand attachment content fetch
	// Truncated mirrors ParsedBody.Truncated, plus the whole-message
	// 50 MB cap applied while reading the BODY[] literal (audit
	// finding 26). Persisted via BodyUpdate.Truncated.
	Truncated bool
	// TextPartsFailed mirrors ParsedBody.TextPartsFailed (re-audit
	// finding R10): a text part existed but could not be read, so the
	// message has attachments but no body text for a reason other than
	// "no text parts exist". Carried into BodyUpdate so
	// markUnresolvedAsFailed can tell the two apart.
	TextPartsFailed bool
	// ParseTimedOut mirrors ParsedBody.ParseTimedOut (audit4 finding
	// 22): the parse hit its time budget, so the body and attachment
	// metadata are incomplete and must not be stored as complete.
	ParseTimedOut bool
	// EmptyFetch is set when the server returned an empty body for a
	// message it was asked for (audit4 finding 23): nothing was
	// fetched at all, so the message must not be charged body_failed.
	EmptyFetch     bool
	SMIMEResult    *smime.SignatureResult // S/MIME verification result
	SMIMERawBody   []byte                 // Raw S/MIME body for on-view processing
	SMIMEEncrypted bool                   // Whether the message is encrypted
	PGPRawBody     []byte                 // Raw PGP body for on-view processing
	PGPEncrypted   bool                   // Whether the message is PGP encrypted
	// IsReaction is set when the message is a reaction email whose reaction
	// was linked to its original (recorded + hidden). Such messages get no
	// body update: their body was consumed as a reaction.
	IsReaction bool

	// Size signals used by shouldChargeFailure to distinguish "true empty
	// body" from "server-side truncation". ReportedSize comes from the
	// IMAP RFC822.SIZE response item; ReceivedBytes is what we actually
	// read from the BODY[] literal. A meaningful shortfall between the
	// two (and below maxMessageSize, to exclude Daak's own cap) means
	// the FETCH was likely truncated and we should NOT persist the
	// failure — the next sync may succeed.
	ReportedSize  int64
	ReceivedBytes int64
}

// bodyUpdateFromProcessedBody converts a fetched body into the store
// update. Shared by the batch body-fetch path and the on-demand
// FetchMessageBody so both persist exactly the same fields — notably the
// raw S/MIME/PGP bodies that make an encrypted message decryptable on
// view. (Verification status is deliberately not carried: it is computed
// fresh on each view.)
func bodyUpdateFromProcessedBody(pb *ProcessedBody) message.BodyUpdate {
	return message.BodyUpdate{
		MessageID:       pb.MessageID,
		BodyHTML:        pb.BodyHTML,
		BodyText:        pb.BodyText,
		Snippet:         pb.Snippet,
		HasAttachments:  pb.HasAttachments,
		Truncated:       pb.Truncated,
		TextPartsFailed: pb.TextPartsFailed,
		SMIMERawBody:    pb.SMIMERawBody,
		SMIMEEncrypted:  pb.SMIMEEncrypted,
		PGPRawBody:      pb.PGPRawBody,
		PGPEncrypted:    pb.PGPEncrypted,
	}
}

// deferBodyUpdate reports whether a fetched body must NOT be persisted as
// fetched yet (re-audit finding R10, retry half): the fetch produced
// attachments but no body text, and the FETCH itself looks server-truncated
// (received well below the IMAP-reported size — shouldChargeFailure says
// don't charge). Persisting it would store body_fetched=1 with
// has_attachments=1, a combination the self-healing body queue never
// re-selects, so the missing text would be lost silently. Leaving
// body_fetched=0 keeps the message queued, and the next sync re-fetches
// it — including re-running reaction detection on the re-parse.
//
// Only the truncated case defers here. A full-size fetch whose text parts
// failed is charged instead: markUnresolvedAsFailed flags it
// body_failed=1 (via BodyUpdate.HasUsableContent), and the viewer offers
// a manual retry. A genuinely attachment-only message (full fetch, no
// text parts, no read failure) is complete and persists normally.
//
// A timed-out parse (audit4 finding 22) also defers: the fallback body
// is partial and its attachment metadata unknown, so persisting it
// would store a "complete" body with its attachments silently dropped.
func deferBodyUpdate(pb *ProcessedBody) bool {
	if pb == nil || pb.IsReaction {
		return false
	}
	if pb.ParseTimedOut {
		return true
	}
	if pb.BodyText != "" || pb.BodyHTML != "" || pb.SMIMEEncrypted || pb.PGPEncrypted {
		return false
	}
	if !pb.HasAttachments {
		return false
	}
	return !shouldChargeFailure(pb.ReceivedBytes, pb.ReportedSize)
}

// isBodyTruncated reports whether a fetched body was cut short by Daak's
// own size caps (audit finding 26): the parser hit the 10 MB part cap
// (parsedTruncated), or the BODY[] literal hit the 50 MB message cap
// (receivedBytes at the cap — read with a maxMessageSize+1 limit so an
// exactly-at-cap message is not misread as truncated). A shortfall below
// the cap is server-side truncation instead, which shouldChargeFailure
// already defers (leaving body_fetched=0 for a retry) — it is not a
// cap truncation and must not set this flag.
func isBodyTruncated(receivedBytes int64, parsedTruncated bool) bool {
	return parsedTruncated || receivedBytes > maxMessageSize
}

// capRawBytes trims a BODY[] literal read with a maxMessageSize+1 limit
// to maxMessageSize and reports whether bytes were cut (re-audit finding
// R20). A message landing exactly on the cap is not truncated — only a
// read past the cap means the bytes in hand are only the first part of
// the message. Shared by the server-search path and the raw-message
// fetch (view-source), which previously both read with a bare
// maxMessageSize limit and silently cut over-cap messages with no
// signal at all.
func capRawBytes(raw []byte) ([]byte, bool) {
	if int64(len(raw)) > maxMessageSize {
		return raw[:maxMessageSize], true
	}
	return raw, false
}

// FetchMessageBody fetches the body for a single message on-demand.
// Uses streaming fetch internally to avoid blocking on .Collect().
func (e *Engine) FetchMessageBody(ctx context.Context, accountID, messageID string) (*message.Message, error) {
	// Get message from store to get UID and folder
	uid, folderID, err := e.messageStore.GetMessageUIDAndFolder(messageID)
	if err != nil {
		return nil, fmt.Errorf("failed to get message info: %w", err)
	}

	// Get folder to get path
	f, err := e.folderStore.Get(folderID)
	if err != nil {
		return nil, fmt.Errorf("failed to get folder: %w", err)
	}

	e.log.Debug().
		Str("messageID", messageID).
		Uint32("uid", uid).
		Str("folder", f.Path).
		Msg("Fetching message body on-demand")

	// Get a connection from the pool
	conn, err := e.pool.GetConnection(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to get connection: %w", err)
	}
	defer e.pool.Release(conn)

	// Select the mailbox
	_, err = conn.Client().SelectMailbox(ctx, f.Path)
	if err != nil {
		return nil, fmt.Errorf("failed to select mailbox: %w", err)
	}

	// Use fetchMessageBodiesBatch for streaming fetch (avoids .Collect() blocking)
	uidToMessageID := map[uint32]string{uid: messageID}
	results, err := e.fetchMessageBodiesBatch(ctx, conn.Client().RawClient(), uidToMessageID)
	if err != nil {
		return nil, fmt.Errorf("fetch body failed: %w", err)
	}

	result, ok := results[uid]
	if !ok || result == nil {
		// The server did not return this UID. That does not prove the
		// message is gone: a transient empty fetch, or a just-moved
		// message whose destination sync hasn't completed yet, looks
		// identical — and deleting here destroys local state (read flag,
		// enrichment) the server copy may still hold. Leave the row so
		// the next open (or sync) retries it. Only a confirmed expunge —
		// the UID missing from a complete folder listing during sync —
		// deletes local rows (see reconcileUIDs).
		e.log.Warn().Str("messageID", messageID).Uint32("uid", uid).Msg("Message body not returned by server, leaving local copy")
		return nil, fmt.Errorf("message not found on server")
	}

	// Update message in store, including the raw S/MIME/PGP bodies: they
	// are what make an encrypted message decryptable on view, and the
	// on-demand path previously dropped them while still marking the
	// message body_fetched — permanently blank for encrypted mail.
	if !result.IsReaction {
		// An encrypted message whose raw body wasn't captured must NOT be
		// marked body_fetched: the row would be excluded from re-fetch
		// and could never be decrypted. Leave it unfetched so the next
		// body pass retries it.
		if (result.SMIMEEncrypted && len(result.SMIMERawBody) == 0) ||
			(result.PGPEncrypted && len(result.PGPRawBody) == 0) {
			return nil, fmt.Errorf("encrypted message body could not be stored: raw body missing")
		}
		bu := bodyUpdateFromProcessedBody(result)
		if deferBodyUpdate(result) {
			// R10 retry half: an attachment-only result from a
			// truncated FETCH is not marked fetched on open either —
			// body_fetched stays 0, so the background pass retries
			// it. The attachments below are still stored.
			e.log.Info().Str("messageID", messageID).Msg("On-demand body fetch looked truncated, leaving body unfetched for retry")
		} else {
			if err := e.messageStore.UpdateBody(bu); err != nil {
				return nil, fmt.Errorf("failed to update message body: %w", err)
			}
			// R10 flag half: a full-size fetch that produced no usable
			// content — text parts failed to read, or a genuinely
			// empty body — is flagged body_failed so the viewer can
			// offer a retry instead of showing a permanently blank
			// message as complete. UpdateBody only clears the flag
			// on usable content, so flagging after the persist
			// cannot be undone by it; a later successful fetch
			// clears it.
			if !bu.HasUsableContent() {
				if err := e.messageStore.MarkBodyFailed([]string{messageID}); err != nil {
					e.log.Warn().Err(err).Str("messageID", messageID).Msg("Failed to persist body-parse-failed flag after on-demand fetch")
				}
			}
			// Full sync-time enrichment for the on-demand body fetch.
			if res := e.enrichBody(messageID, result.BodyText, result.Snippet); res != nil {
				if err := e.messageStore.UpdateEnrichment(messageID, *res); err != nil {
					e.log.Warn().Err(err).Str("messageID", messageID).Msg("Failed to store enrichment after on-demand body fetch")
				}
			}
		}
	}

	// Store attachments if present. Replace, don't append: the batch
	// body-fetch path stores via CreateBatch (delete-first), but a plain
	// Create here doubles the rows when this on-demand fetch runs after
	// the batch already stored the set. The app-level BodyFetched guard
	// is check-then-act — it reads BodyFetched before the IMAP fetch —
	// so a batch applying mid-fetch, or two on-demand fetches racing,
	// both pass it and each stores a full second copy under fresh ids.
	// Nov 21: a 5-file message showed each attachment twice (10 rows).
	if result.HasAttachments && e.attachmentStore != nil && !result.IsReaction {
		if err := e.attachmentStore.CreateBatch(result.Attachments); err != nil {
			e.log.Debug().Err(err).Msg("Failed to save attachment metadata")
		}
	}

	// Return updated message
	return e.messageStore.Get(messageID)
}

// fetchMessageBodiesBatch fetches bodies for multiple messages in a single IMAP command
// The mailbox must already be selected by the caller.
// Returns a map of UID -> ProcessedBody for successfully fetched messages.
//
// Uses streaming (Next() loop) instead of Collect() to:
// - Avoid indefinite blocking if connection hangs
// - Allow context cancellation between messages
// - Return partial results if connection dies mid-batch
func (e *Engine) fetchMessageBodiesBatch(ctx context.Context, client *imapclient.Client, uidToMessageID map[uint32]string) (map[uint32]*ProcessedBody, error) {
	if len(uidToMessageID) == 0 {
		return make(map[uint32]*ProcessedBody), nil
	}

	// Check context
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// Build UID set for batch fetch
	uidSet := imap.UIDSet{}
	for uid := range uidToMessageID {
		uidSet.AddNum(imap.UID(uid))
	}

	e.log.Debug().
		Int("count", len(uidToMessageID)).
		Msg("Fetching message bodies in batch")

	fetchOptions := &imap.FetchOptions{
		UID: true,
		BodySection: []*imap.FetchItemBodySection{
			{
				Specifier: imap.PartSpecifierNone, // Full message
				Peek:      true,                   // Don't mark as read
			},
		},
		RFC822Size: true,
	}

	fetchCmd := client.Fetch(uidSet, fetchOptions)
	results := make(map[uint32]*ProcessedBody)

	// Stream messages one at a time instead of blocking on Collect()
	// This allows cancellation between messages and returns partial results on error
	for {
		// Check for cancellation between messages
		if ctx.Err() != nil {
			fetchCmd.Close()
			e.log.Warn().
				Int("fetched", len(results)).
				Int("requested", len(uidToMessageID)).
				Msg("Fetch cancelled, returning partial results")
			return results, ctx.Err()
		}

		msg := fetchCmd.Next()
		if msg == nil {
			break
		}

		// Extract UID and body section from streamed message
		var fetchedUID imap.UID
		var rawBytes []byte
		var gotBodySection bool
		var reportedSize int64    // RFC822.SIZE; 0 if server didn't return it
		var messageTruncated bool // BODY[] literal hit the 50 MB cap (finding 26)

		for {
			item := msg.Next()
			if item == nil {
				break
			}

			switch data := item.(type) {
			case imapclient.FetchItemDataUID:
				fetchedUID = data.UID
			case imapclient.FetchItemDataRFC822Size:
				// Captured so shouldChargeFailure can compare against bytes
				// actually read and detect server-side truncation before
				// persisting body_failed = 1.
				reportedSize = int64(data.Size)
			case imapclient.FetchItemDataBodySection:
				gotBodySection = true
				// Read body from literal reader with size limit to prevent memory exhaustion.
				// The limit is maxMessageSize+1 so a message that lands
				// exactly on the cap is not misread as truncated: only
				// a read past the cap means bytes were cut (finding 26).
				if data.Literal != nil {
					lr := io.LimitReader(data.Literal, maxMessageSize+1)
					var err error
					rawBytes, err = io.ReadAll(lr)
					if err != nil {
						e.log.Warn().
							Err(err).
							Uint32("uid", uint32(fetchedUID)).
							Msg("Failed to read body literal, continuing with partial data")
						// Keep whatever we got (may be partial)
					}
					// Past the cap: keep only the first maxMessageSize
					// bytes for parsing, and flag the message truncated
					// instead of silently storing it as complete. The
					// flag is persisted via ProcessedBody.Truncated;
					// body_fetched stays 1 — a re-fetch would hit the
					// same cap, so there is nothing to retry.
					if isBodyTruncated(int64(len(rawBytes)), false) {
						rawBytes = rawBytes[:maxMessageSize]
						messageTruncated = true
						e.log.Warn().
							Uint32("uid", uint32(fetchedUID)).
							Int64("maxSize", maxMessageSize).
							Msg("Message body truncated at size limit")
					}
				} else {
					e.log.Warn().
						Uint32("uid", uint32(fetchedUID)).
						Msg("Body section has nil Literal reader")
				}
			}
		}

		// Log if we didn't receive a body section at all
		if !gotBodySection && fetchedUID != 0 {
			e.log.Warn().
				Uint32("uid", uint32(fetchedUID)).
				Msg("No body section in IMAP response for message")
		}

		uid := uint32(fetchedUID)
		if uid == 0 {
			e.log.Warn().Msg("Received message without UID in batch response")
			continue
		}

		messageID, ok := uidToMessageID[uid]
		if !ok {
			e.log.Warn().Uint32("uid", uid).Msg("Received unexpected UID in batch response")
			continue
		}

		if len(rawBytes) == 0 {
			// An empty fetch is not proof the message is gone (transient
			// failure, or a just-moved message not yet on the server in
			// this folder). Never delete the local row here: leave it so
			// the next fetch retries it. Only a confirmed expunge during
			// sync deletes local rows (see reconcileUIDs). Record the
			// empty fetch explicitly (audit4 finding 23) so the
			// background pass knows the server returned nothing at
			// all — without this marker the message is charged
			// body_failed as "requested but not returned" and is
			// never retried.
			e.log.Warn().Uint32("uid", uid).Str("messageID", messageID).Msg("Empty message body — leaving local copy")
			results[uid] = &ProcessedBody{
				MessageID:     messageID,
				EmptyFetch:    true,
				ReportedSize:  reportedSize,
				ReceivedBytes: 0,
			}
			continue
		}

		e.log.Debug().
			Uint32("uid", uid).
			Int("bodySize", len(rawBytes)).
			Msg("Processing message body")

		// Parse body content with timeout, extracting attachments in the same pass
		parsed := e.parseMessageBodyFull(rawBytes, messageID, 30*time.Second)

		// A detected reaction is consumed here, not stored as a body: when
		// its original is known the reaction is recorded and the email is
		// hidden (IsReaction: no body update downstream); when the original
		// hasn't synced yet the reaction is recorded pending and the email
		// keeps flowing as a regular message below.
		if parsed.Reaction != nil && e.handleReaction(messageID, parsed.Reaction) {
			results[uid] = &ProcessedBody{
				MessageID:     messageID,
				IsReaction:    true,
				ReportedSize:  reportedSize,
				ReceivedBytes: int64(len(rawBytes)),
			}
			continue
		}

		// Sanitize HTML
		bodyHTML := parsed.BodyHTML
		if bodyHTML != "" {
			bodyHTML = e.sanitizer.Sanitize(bodyHTML)
		}

		// Generate snippet
		var snippet string
		if parsed.BodyText != "" {
			snippet = generateSnippet(parsed.BodyText, 200)
		} else if bodyHTML != "" {
			snippet = generateSnippet(stripHTMLTags(bodyHTML), 200)
		}

		results[uid] = &ProcessedBody{
			MessageID:       messageID,
			BodyHTML:        bodyHTML,
			BodyText:        parsed.BodyText,
			Snippet:         snippet,
			HasAttachments:  parsed.HasAttachments,
			Attachments:     parsed.Attachments,
			RawBytes:        rawBytes,
			Truncated:       messageTruncated || parsed.Truncated,
			TextPartsFailed: parsed.TextPartsFailed,
			ParseTimedOut:   parsed.ParseTimedOut,
			SMIMEResult:     parsed.SMIMEResult,
			SMIMERawBody:    parsed.SMIMERawBody,
			SMIMEEncrypted:  parsed.SMIMEEncrypted,
			PGPRawBody:      parsed.PGPRawBody,
			PGPEncrypted:    parsed.PGPEncrypted,
			ReportedSize:    reportedSize,
			ReceivedBytes:   int64(len(rawBytes)),
		}
	}

	if err := fetchCmd.Close(); err != nil {
		e.log.Warn().Err(err).
			Int("fetched", len(results)).
			Int("requested", len(uidToMessageID)).
			Msg("Fetch close error")
		if imapPkg.IsConnectionError(err) {
			// The socket died mid-batch — network drop, or the pool
			// force-closed under us for system sleep (#509). Report
			// the failure so the caller discards the connection and
			// retries, instead of treating the unreturned IDs as
			// server-refused and charging them body_failed.
			return results, err
		}
		// A tagged server refusal: return what we have, don't fail
		// completely. Partial content is better than no content.
	}

	e.log.Debug().
		Int("fetched", len(results)).
		Int("requested", len(uidToMessageID)).
		Msg("Batch fetch complete")

	return results, nil
}

// bodyTruncationThreshold is the fraction of the IMAP-reported size below
// which a received body is considered suspiciously short — likely truncated
// in transit rather than legitimately empty. Tuned for the typical case of
// a multipart message: small IMAP framing variations stay above this floor,
// but a real loss of bytes (a clearly-cut-off response) falls under it.
const bodyTruncationThreshold = 0.8

// shouldChargeFailure decides whether a message that came back with no
// usable body should be persisted as body_failed=1. Returns false when the
// signals suggest the failure was a transient truncation, in which case
// the next sync may succeed — so we want to retry rather than permanently
// skip the message.
//
// Decision table (all comparisons in bytes):
//
//	reportedSize == 0          → charge   (no signal to defer on; treat as definitive)
//	received    >= maxMsgSize  → charge   (Daak's own cap, not server truncation; next fetch hits same wall)
//	received    <  reported*T  → DON'T    (clear shortfall; likely server-side truncation)
//	otherwise                  → charge   (received is close enough to expected; the empty body is real)
//
// Kept as a pure function (no Engine receiver) so it can be unit-tested
// against synthetic inputs without standing up a full sync engine.
func shouldChargeFailure(receivedBytes, reportedSize int64) bool {
	if reportedSize <= 0 {
		return true
	}
	if receivedBytes >= maxMessageSize {
		return true
	}
	threshold := int64(float64(reportedSize) * bodyTruncationThreshold)
	return receivedBytes >= threshold
}

// splitFetchableIDs partitions a batch of message IDs into the ones the
// server can actually be asked for (a real UID came back from
// GetMessageUIDsAndFolder) and the ones with no server UID yet — just-moved
// messages carrying a negative placeholder UID, which the plural lookup
// skips exactly as the singular lookup refuses them. Only the fetchable IDs
// may be passed to markUnresolvedAsFailed: charging a placeholder ID
// body_failed would strand it for ever, because every
// GetMessagesWithoutBody variant requires body_failed = 0 while only the
// destination sync can resolve the real UID. Kept pure so the partition
// itself is unit-testable without standing up a sync engine.
func splitFetchableIDs(batchIDs []string, uidInfos map[string]message.UIDInfo) (fetchable, skipped []string) {
	for _, id := range batchIDs {
		if _, ok := uidInfos[id]; ok {
			fetchable = append(fetchable, id)
		} else {
			skipped = append(skipped, id)
		}
	}
	return fetchable, skipped
}

// markUnresolvedAsFailed persists messages.body_failed=1 for any requested ID
// whose body parsed to nothing usable AND wasn't encrypted, OR whose UID the server
// didn't return at all. Encrypted messages (which legitimately carry empty
// plaintext until view-time decryption) are treated as resolved, as are
// genuinely attachment-only messages (the fetch succeeded — the attachments
// were extracted and no text parts existed — so there is nothing to retry;
// flagging them would leave them permanently body-less for no reason).
// Re-audit finding R10 narrows that last case: an attachment-only result
// whose text parts failed to read (BodyUpdate.TextPartsFailed, recorded at
// parse time) is NOT resolved — HasUsableContent says so — so a full-size
// fetch is flagged here, and a truncated one is deferred by
// shouldChargeFailure below (and its BodyUpdate was already withheld by
// deferBodyUpdate, so body_fetched stays 0 and the next sync retries it,
// re-running reaction detection on the re-parse). The flag excludes the
// message from future body-fetch queries via the body_failed=0 guard in
// GetMessagesWithoutBody/AndSize/Count (see migration v39). It is NOT
// permanent: a Force Resync (ClearBodiesForFolder) resets it for the whole
// folder, a later body persist carrying usable content clears it, and the
// viewer offers a manual retry for flagged messages (BodyFailed is
// exposed to the frontend).
//
// consumedIDs are messages whose bodies were consumed without a body update
// — linked reaction emails, hidden by handleReaction. They count as
// resolved so they are never flagged body_failed.
//
// sizes carries the per-message (received, reported) byte counts captured
// during FETCH so shouldChargeFailure can defer marking when the response
// was likely server-side truncation. IDs absent from sizes — typically
// requested-but-not-returned — fall through to the "no signal" branch and
// are charged (server returned nothing despite RFC822.SIZE being requested:
// either a server bug or a persistent permission issue, both worth bounding).
//
// Without this persistence, the previous in-memory failedParseAttempts map
// reset every sync cycle and re-fetched the same unparseable IDs forever.
// fetchedSize records what the IMAP server said the message size was
// (RFC822.SIZE) vs what we actually read from the BODY[] literal. Used by
// shouldChargeFailure to decide whether to defer marking a message failed.
type fetchedSize struct {
	received int64
	reported int64
}

// deferredIDs are messages whose fetch produced no storable body for a
// reason that must never charge body_failed: a parse that timed out
// (audit4 finding 22 — the body is partial, retry next sync) or a
// fetch that returned nothing at all (audit4 finding 23 — an empty
// fetch is not proof of a permanently unparseable message). They are
// deferred like truncated fetches, regardless of the size signal.
//
// Returns the IDs that remain body-fetch candidates after this call —
// the deferred ones, plus any whose body_failed flag could not be
// persisted. They still match the candidate query (body_fetched=0,
// body_failed=0), so the caller must not select them again within the
// same run or the batch loop re-fetches them for ever (upstream
// hkdb/aerion#482/#524); they are retried on the next run instead.
func (e *Engine) markUnresolvedAsFailed(requestedIDs []string, updates []message.BodyUpdate, sizes map[string]fetchedSize, consumedIDs []string, deferredIDs map[string]bool) []string {
	if len(requestedIDs) == 0 {
		return nil
	}
	resolved := make(map[string]bool, len(updates))
	for _, u := range updates {
		// One shared definition of "usable" (see BodyUpdate.HasUsableContent):
		// body text/HTML, an encrypted payload, or attachments. Anything
		// else means the fetch produced nothing worth keeping.
		if u.HasUsableContent() {
			resolved[u.MessageID] = true
		}
	}
	for _, id := range consumedIDs {
		resolved[id] = true
	}
	var failedIDs []string
	var stillCandidates []string
	for _, id := range requestedIDs {
		if resolved[id] {
			continue
		}
		if deferredIDs[id] {
			stillCandidates = append(stillCandidates, id)
			continue
		}
		// Defer marking when the response looks truncated — retrying next
		// sync may succeed. shouldChargeFailure returns true when no size
		// signal exists (id not in sizes map → zero values → reported=0).
		s := sizes[id]
		if !shouldChargeFailure(s.received, s.reported) {
			stillCandidates = append(stillCandidates, id)
			continue
		}
		failedIDs = append(failedIDs, id)
	}
	if len(stillCandidates) > 0 {
		e.log.Info().Int("count", len(stillCandidates)).Msg("Deferred marking bodies as parse-failed; FETCH looked truncated, will retry next sync")
	}
	if len(failedIDs) == 0 {
		return stillCandidates
	}
	if err := e.messageStore.MarkBodyFailed(failedIDs); err != nil {
		e.log.Warn().Err(err).Int("count", len(failedIDs)).Msg("Failed to persist body-parse-failed flag")
		// The flag never landed, so these still match the candidate
		// query too — report them with the deferred IDs.
		return append(stillCandidates, failedIDs...)
	}
	e.log.Info().Int("count", len(failedIDs)).Msg("Marked message bodies as parse-failed; excluded from future sync")
	return stillCandidates
}

// selectBodyBatch picks the next batch from the candidate list under the
// hybrid byte+count limits, skipping IDs already attempted in this run
// (skip). Skipped IDs are passed over, not treated as a full batch, so
// fetchable candidates behind a run of deferred messages are still
// reached; an empty result means nothing unattempted remains and the
// run is done. Kept pure so the selection is unit-testable.
func selectBodyBatch(candidates []message.MessageWithSize, skip map[string]bool, maxMessages int, maxBytes int64) []string {
	var batchIDs []string
	var batchBytes int64
	for _, msg := range candidates {
		if skip[msg.ID] {
			continue
		}
		msgSize := int64(msg.Size)
		if msgSize <= 0 {
			msgSize = 10 * 1024 // Assume 10KB for messages with unknown size
		}

		// Check if adding this message would exceed limits
		wouldExceedBytes := batchBytes+msgSize > maxBytes && len(batchIDs) >= bodyBatchMinMessages
		wouldExceedCount := len(batchIDs) >= maxMessages

		if wouldExceedBytes || wouldExceedCount {
			break // Batch is full
		}

		batchIDs = append(batchIDs, msg.ID)
		batchBytes += msgSize
	}
	return batchIDs
}

// FetchBodiesInBackground fetches bodies for messages that don't have them yet.
// This is called after headers sync to fetch bodies in the background.
// syncPeriodDays limits body fetching to messages within the sync period (0 = all messages).
//
// OPTIMIZED: Uses batch IMAP FETCH to fetch multiple message bodies in a single command,
// reducing network round-trips significantly. Uses hybrid byte+count batching (like Geary)
// for memory safety and efficiency:
//   - Max 512KB per batch (memory bounded)
//   - Max 50 messages per batch (even if small)
//   - Min 1 message per batch (handles oversized emails)
//
// Pipeline design for maximum throughput:
//  1. Wait for previous batch's goroutine (if any)
//  2. Apply DB updates from previous batch
//  3. Query candidates and build byte-aware batch
//  4. Fetch bodies via IMAP
//  5. Launch goroutine to parse/sanitize (DB update happens in step 2 of next iteration)
//  6. Repeat
//
// This allows IMAP fetch (network-bound) to run in parallel with parsing (CPU-bound).
// DB updates are synchronous relative to the next DB query to prevent race conditions.
//
// Uses a single IMAP connection for efficiency (reuses connection for all body fetches).
// Includes error recovery: on connection errors, discards dead connection and gets a new one.
// Returns error only if connection recovery fails - individual message failures are logged and skipped.
func (e *Engine) FetchBodiesInBackground(ctx context.Context, accountID, folderID string, syncPeriodDays int) error {
	// Check context at start
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Serialize with other body fetches on this folder: two concurrent runs
	// can both see body_fetched=0 and double-insert attachment rows (plain
	// INSERT, no unique constraint). Separate key namespace from the header
	// lock so header reconciles never queue behind body downloads.
	unlock, err := e.folderLocks.lock(ctx, "body:"+folderID)
	if err != nil {
		return err
	}
	defer unlock()

	// Bound concurrent body fetches per account so they can't hold every pool
	// slot (see bodyFetchConcurrency). Taken after the folder lock so a fetch
	// queued here already owns its folder.
	gateWait := time.Now()
	release, err := e.bodyGate.acquire(ctx, accountID)
	if err != nil {
		return err
	}
	defer release()
	if waited := time.Since(gateWait); waited > time.Second {
		e.log.Debug().Str("account", accountID).Str("folderID", folderID).Dur("waited", waited).Msg("Body fetch waited for account slot")
	}

	// Get folder to get path
	f, err := e.folderStore.Get(folderID)
	if err != nil {
		return fmt.Errorf("failed to get folder: %w", err)
	}

	// Calculate sync date cutoff
	var sinceDate time.Time
	if syncPeriodDays > 0 {
		sinceDate = time.Now().AddDate(0, 0, -syncPeriodDays)
	}

	e.log.Debug().
		Str("account", accountID).
		Str("folder", f.Path).
		Int("syncPeriodDays", syncPeriodDays).
		Msg("Fetching message bodies in background (hybrid batch mode)")

	// Get a SINGLE connection from the pool - reused for all body fetches
	conn, err := e.pool.GetConnection(ctx, accountID)
	if err != nil {
		return fmt.Errorf("failed to get connection: %w", err)
	}
	// Note: We manage connection lifecycle manually due to recovery logic
	// Don't use defer e.pool.Release(conn) - we handle it explicitly

	// Select the mailbox ONCE
	_, err = conn.Client().SelectMailbox(ctx, f.Path)
	if err != nil {
		e.pool.Release(conn)
		return fmt.Errorf("failed to select mailbox: %w", err)
	}

	// Get total count of messages without body (respecting sync period)
	totalWithoutBody, err := e.messageStore.CountMessagesWithoutBody(folderID, sinceDate)
	if err != nil {
		e.pool.Release(conn)
		return fmt.Errorf("failed to count messages without body: %w", err)
	}

	if totalWithoutBody == 0 {
		e.log.Info().Msg("All messages have bodies, nothing to fetch")
		// Emit 1/1 so frontend shows 100% complete for bodies phase
		e.emitProgress(accountID, folderID, 1, 1, "bodies")
		e.pool.Release(conn)
		return nil
	}

	e.log.Info().Int("count", totalWithoutBody).Msg("Fetching message bodies (hybrid batch mode)")

	// Emit initial progress so frontend knows body fetch has started
	e.emitProgress(accountID, folderID, 0, totalWithoutBody, "bodies")

	// Tracking for error recovery and progress
	failedBatches := 0      // consecutive batch failures
	connectionFailures := 0 // total connection recovery attempts
	fetched := 0
	failed := 0

	// attemptedThisRun remembers, for this run only, every message ID
	// already asked of the server (plus IDs with no server UID yet).
	// Deferred messages — empty fetch, truncated-looking FETCH,
	// timed-out parse — correctly keep body_failed = 0 so the next sync
	// retries them, which also means the candidate query keeps
	// returning them within this run: without this set, one such
	// message re-fetches in a tight loop for ever (upstream
	// hkdb/aerion#482/#524). They are skipped when building later
	// batches and remain candidates for the next run.
	attemptedThisRun := make(map[string]bool)

	// stillCandidatesThisRun is the subset of attemptedThisRun known to
	// still match the candidate query (deferred, placeholder-UID, or a
	// body persist that failed). The candidate query is LIMITed and
	// newest-first, so a head full of these would hide every fetchable
	// message behind it; the query limit grows by this count so fresh
	// candidates are always included.
	stillCandidatesThisRun := make(map[string]bool)
	rememberStillCandidates := func(ids []string) {
		for _, id := range ids {
			attemptedThisRun[id] = true
			stillCandidatesThisRun[id] = true
		}
	}

	// Note: parse-failure tracking is persisted in messages.body_failed (v39).
	// Once a fetch returns nothing usable for a message and the failure is
	// charged, MarkBodyFailed flags it and GetMessagesWithoutBodyAndSize
	// excludes it from future queries, across sessions. The in-memory sets
	// above cover only what body_failed deliberately does not: deferrals.

	// Processing result from goroutine - contains parsed data ready for DB.
	// requestedIDs is every message the batch asked the server for, so we can
	// tell which IDs came back unresolved (parsed empty AND not encrypted, or
	// not returned at all) and persist their failure via MarkBodyFailed.
	// sizes maps messageID → (received bytes, IMAP-reported size) so
	// markUnresolvedAsFailed can defer flagging when the FETCH looks truncated.
	// consumedIDs are messages whose bodies were consumed without a body
	// update (linked reaction emails); they count as resolved.
	type processingResult struct {
		requestedIDs []string
		bodyUpdates  []message.BodyUpdate
		attachments  []*message.Attachment
		sizes        map[string]fetchedSize
		consumedIDs  []string
		// deferredIDs are messages that must never be charged
		// body_failed: timed-out parses (finding 22) and empty
		// fetches (finding 23). They stay unfetched for retry.
		deferredIDs  map[string]bool
		fetchedCount int
	}

	// Channel and pending state for pipelined processing
	var pendingResultChan chan processingResult

	// Start heartbeat logging for long operations - shows sync is alive during long fetches
	heartbeatCtx, cancelHeartbeat := context.WithCancel(ctx)
	defer cancelHeartbeat()

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				e.log.Info().
					Int("fetched", fetched).
					Int("total", totalWithoutBody).
					Int("failed", failed).
					Str("folder", f.Path).
					Msg("Body fetch in progress (heartbeat)")
			case <-heartbeatCtx.Done():
				return
			}
		}
	}()

	for {
		// Step 1: Wait for previous batch's goroutine (if any)
		// Step 2: Apply DB updates from previous batch
		if pendingResultChan != nil {
			e.log.Debug().Msg("Waiting for previous batch goroutine to complete")
			result := <-pendingResultChan
			e.log.Debug().
				Int("bodyUpdates", len(result.bodyUpdates)).
				Int("attachments", len(result.attachments)).
				Int("fetchedCount", result.fetchedCount).
				Msg("Received result from processing goroutine")

			// Persist parse failures via messages.body_failed so the next
			// sync doesn't re-fetch these from IMAP. A message is "resolved"
			// if its parsed body is non-empty OR it's encrypted (encrypted
			// bodies are intentionally empty until decrypted at view time)
			// OR it has attachments. Everything else — including IDs the
			// server didn't return — gets flagged, unless it was deferred
			// (empty/truncated/timed-out fetch), in which case it stays a
			// candidate for the next run and is skipped for the rest of
			// this one. The flag is cleared by a Force Resync or a later
			// successful body persist.
			rememberStillCandidates(e.markUnresolvedAsFailed(result.requestedIDs, result.bodyUpdates, result.sizes, result.consumedIDs, result.deferredIDs))

			// Apply database updates - MUST complete before querying next batch
			if len(result.bodyUpdates) > 0 {
				e.log.Debug().Int("count", len(result.bodyUpdates)).Msg("Applying batch DB update")
				if err := e.messageStore.UpdateBodiesBatch(result.bodyUpdates); err != nil {
					e.log.Warn().Err(err).Msg("Failed to batch update bodies")
					failed += result.fetchedCount
					// Nothing was persisted, so these still match the
					// candidate query: skip them for this run rather
					// than re-fetching the same batch for ever.
					for _, u := range result.bodyUpdates {
						rememberStillCandidates([]string{u.MessageID})
					}
				} else {
					fetched += result.fetchedCount
					e.log.Debug().Int("fetched", fetched).Int("total", totalWithoutBody).Msg("DB update successful")
				}
			} else {
				e.log.Warn().Int("fetchedCount", result.fetchedCount).Msg("No body updates in result - bodies may be lost!")
			}
			if len(result.attachments) > 0 {
				if err := e.attachmentStore.CreateBatch(result.attachments); err != nil {
					e.log.Warn().Err(err).Msg("Failed to batch create attachments")
					// Attachments failed but bodies were saved, don't count as failed
				}
			}

			// Emit progress after DB update completes
			e.log.Debug().Int("fetched", fetched).Int("total", totalWithoutBody).Msg("Emitting progress")
			e.emitProgress(accountID, folderID, fetched, totalWithoutBody, "bodies")
			pendingResultChan = nil
		}

		// Check context before starting new batch
		if ctx.Err() != nil {
			e.log.Info().Msg("Body fetch cancelled")
			e.pool.Release(conn)
			return ctx.Err()
		}

		// Step 3: Query candidates and build byte-aware batch
		// Get more candidates than we'll use to allow for byte-based
		// selection. The limit grows by the still-candidate count so
		// deferred messages at the head of the newest-first list never
		// hide fetchable messages behind them.
		candidates, err := e.messageStore.GetMessagesWithoutBodyAndSize(folderID, bodyBatchQueryLimit+len(stillCandidatesThisRun), sinceDate)
		if err != nil {
			e.pool.Release(conn)
			return fmt.Errorf("failed to get messages without body: %w", err)
		}

		e.log.Debug().
			Int("candidates", len(candidates)).
			Int("fetched", fetched).
			Int("failed", failed).
			Msg("Queried candidates for next batch")

		if len(candidates) == 0 {
			e.log.Info().Msg("No more candidates, body sync complete")
			break // All done
		}

		// Note: candidates already excludes any message with body_failed=1
		// (enforced by GetMessagesWithoutBodyAndSize since v39), so the
		// in-memory filter that used to live here is gone.

		// Adaptive batch sizing: use smaller batches for large mailboxes
		// This provides faster recovery if one batch fails and more frequent progress updates
		batchMaxMessages := bodyBatchMaxMessages
		batchMaxBytes := int64(bodyBatchMaxBytes)

		if totalWithoutBody > 1000 {
			batchMaxMessages = 25
			batchMaxBytes = 256 * 1024 // 256KB
			// Log only once (when we first enter the large mailbox mode)
			if fetched == 0 && failed == 0 {
				e.log.Info().
					Int("totalMessages", totalWithoutBody).
					Int("batchMaxMessages", batchMaxMessages).
					Int64("batchMaxBytes", batchMaxBytes).
					Msg("Using smaller batches for large mailbox")
			}
		}

		// Build batch using hybrid byte + count limits, skipping
		// anything already attempted in this run: re-selecting a
		// deferred message would spin the loop on it for ever.
		batchIDs := selectBodyBatch(candidates, attemptedThisRun, batchMaxMessages, batchMaxBytes)

		if len(batchIDs) == 0 {
			e.log.Info().Int("attempted", len(attemptedThisRun)).Msg("No unattempted candidates left, body sync complete for this run")
			break
		}

		e.log.Debug().
			Int("batchSize", len(batchIDs)).
			Msg("Processing batch")

		// Get UIDs for all messages in batch (single DB query)
		uidInfos, err := e.messageStore.GetMessageUIDsAndFolder(batchIDs)
		if err != nil {
			e.log.Warn().Err(err).Msg("Failed to get UIDs for batch, skipping")
			failedBatches++
			if failedBatches > maxMessageRetries {
				e.log.Error().Int("failedBatches", failedBatches).Msg("Too many consecutive batch failures")
				break
			}
			continue
		}

		// Build UID -> messageID map for batch fetch
		uidToMessageID := make(map[uint32]string)
		for msgID, info := range uidInfos {
			uidToMessageID[info.UID] = msgID
		}

		// Only the IDs with a real UID were actually requested from the
		// server: a just-moved message's placeholder UID was skipped by
		// the lookup, so it must never reach markUnresolvedAsFailed as a
		// "requested but unreturned" ID (that would charge it
		// body_failed and strand it). Remember the skipped IDs for this
		// run so later batches don't re-select them.
		requestedIDs, skippedIDs := splitFetchableIDs(batchIDs, uidInfos)
		// Placeholder-UID messages stay candidates until the destination
		// sync resolves them; skip them for the rest of this run.
		rememberStillCandidates(skippedIDs)
		if len(skippedIDs) > 0 {
			e.log.Debug().Strs("messageIDs", skippedIDs).Msg("Skipping messages with no server UID yet in this body-fetch run")
		}

		if len(uidToMessageID) == 0 {
			e.log.Warn().Int("requested", len(batchIDs)).Msg("No valid UIDs found for batch")
			continue
		}

		// Step 4: Fetch bodies via IMAP - single round-trip for all messages in batch
		bodies, fetchErr := e.fetchMessageBodiesBatch(ctx, conn.Client().RawClient(), uidToMessageID)
		if fetchErr != nil {
			// Check if this is a connection error
			if imapPkg.IsConnectionError(fetchErr) {
				connectionFailures++

				// Check if we've exhausted connection recovery attempts
				if connectionFailures > maxConnectionRetries {
					e.log.Error().
						Int("connectionFailures", connectionFailures).
						Msg("Body fetch aborted - connection recovery failed")
					e.pool.Discard(conn)
					return fmt.Errorf("connection recovery failed after %d attempts", connectionFailures)
				}

				e.log.Info().
					Err(fetchErr).
					Int("attempt", connectionFailures).
					Msg("Connection error during batch fetch, attempting recovery")

				// Discard dead connection and get a new one
				e.pool.Discard(conn)

				conn, err = e.pool.GetConnection(ctx, accountID)
				if err != nil {
					return fmt.Errorf("failed to get new connection after error: %w", err)
				}

				// Re-select mailbox on new connection
				_, err = conn.Client().SelectMailbox(ctx, f.Path)
				if err != nil {
					e.pool.Release(conn)
					return fmt.Errorf("failed to select mailbox on new connection: %w", err)
				}

				e.log.Info().Msg("Connection recovered successfully, retrying batch")
				continue // Retry same batch
			}

			// Non-connection error
			e.log.Warn().Err(fetchErr).Msg("Batch fetch failed with non-connection error")
			failedBatches++
			if failedBatches > maxMessageRetries {
				e.log.Error().Int("failedBatches", failedBatches).Msg("Too many consecutive batch failures")
				break
			}
			continue
		}

		// Reset failure counters on success
		failedBatches = 0

		// The server has now been asked for these IDs: whatever the
		// outcome — stored, charged body_failed, or deferred — they are
		// not asked again in this run. (Fetch errors above return via
		// continue before this point, so connection recovery still
		// retries its batch.)
		for _, id := range requestedIDs {
			attemptedThisRun[id] = true
		}

		// If we got no bodies back, persist the failure for every requested
		// ID so they are excluded from future syncs until a Force Resync
		// (or a later successful fetch) clears the flag — otherwise the
		// next cycle would query and FETCH the same UIDs again.
		if len(bodies) == 0 {
			e.log.Warn().Int("requested", len(uidToMessageID)).Msg("IMAP returned no bodies for batch")
			// No size signals here — server returned nothing, so every ID
			// falls through to the "no signal" branch of shouldChargeFailure
			// and gets charged. Pass nil to keep the call sites uniform.
			// requestedIDs (not batchIDs): placeholder-UID messages were
			// never asked of the server, so they must not be charged.
			rememberStillCandidates(e.markUnresolvedAsFailed(requestedIDs, nil, nil, nil, nil))
			failed += len(uidToMessageID)
			continue
		}

		// Step 5: Launch goroutine to build body updates
		// DB update will happen in step 2 of the NEXT iteration
		// Attachments were already extracted during parsing - no re-parse needed!
		resultChan := make(chan processingResult, 1)
		currentBodies := bodies // capture for goroutine

		go func() {
			startTime := time.Now()
			var bodyUpdates []message.BodyUpdate
			var allAttachments []*message.Attachment
			var consumedIDs []string
			sizes := make(map[string]fetchedSize, len(currentBodies))
			deferredIDs := map[string]bool{}

			for _, pb := range currentBodies {
				// Linked reaction emails were consumed during fetch (recorded
				// + hidden): no body update, but they count as resolved so
				// markUnresolvedAsFailed never flags them body_failed.
				if pb.IsReaction {
					consumedIDs = append(consumedIDs, pb.MessageID)
					sizes[pb.MessageID] = fetchedSize{received: pb.ReceivedBytes, reported: pb.ReportedSize}
					continue
				}

				// Empty fetch (finding 23) or timed-out parse
				// (finding 22): nothing storable was produced, so
				// no body update and no attachments — and the
				// message is deferred, never charged body_failed,
				// so the next sync retries it.
				if pb.EmptyFetch || pb.ParseTimedOut {
					sizes[pb.MessageID] = fetchedSize{received: pb.ReceivedBytes, reported: pb.ReportedSize}
					deferredIDs[pb.MessageID] = true
					continue
				}

				// R10 retry half: an attachment-only result from a
				// truncated FETCH is not persisted as fetched — the
				// attachments are still stored below, but body_fetched
				// stays 0 so the next sync re-fetches the missing text
				// (and re-runs reaction detection). The size signal is
				// still recorded so markUnresolvedAsFailed defers
				// flagging it instead of charging body_failed.
				if deferBodyUpdate(pb) {
					sizes[pb.MessageID] = fetchedSize{received: pb.ReceivedBytes, reported: pb.ReportedSize}
					if len(pb.Attachments) > 0 {
						allAttachments = append(allAttachments, pb.Attachments...)
					}
					continue
				}

				// Build body update (same mapping as the on-demand path)
				bu := bodyUpdateFromProcessedBody(pb)
				// Full sync-time enrichment: category + code/reference
				// extraction from the body head. Runs in the processing
				// goroutine so the DB update (next iteration) carries it.
				if res := e.enrichBody(pb.MessageID, pb.BodyText, pb.Snippet); res != nil {
					bu.Enrichment = res
				}
				// Don't cache S/MIME or PGP verification status — computed fresh on each view
				bodyUpdates = append(bodyUpdates, bu)

				sizes[pb.MessageID] = fetchedSize{received: pb.ReceivedBytes, reported: pb.ReportedSize}

				// Use pre-extracted attachments (no re-parsing!)
				if len(pb.Attachments) > 0 {
					allAttachments = append(allAttachments, pb.Attachments...)
				}
			}

			e.log.Debug().
				Int("bodyUpdates", len(bodyUpdates)).
				Int("attachments", len(allAttachments)).
				Dur("elapsed", time.Since(startTime)).
				Msg("Built body updates and attachments for batch")

			resultChan <- processingResult{
				requestedIDs: requestedIDs,
				bodyUpdates:  bodyUpdates,
				attachments:  allAttachments,
				sizes:        sizes,
				consumedIDs:  consumedIDs,
				deferredIDs:  deferredIDs,
				fetchedCount: len(currentBodies),
			}
		}()

		// Mark that we have pending work - will be processed in step 1-2 of next iteration
		pendingResultChan = resultChan
	}

	// Handle final batch if there's pending work
	if pendingResultChan != nil {
		result := <-pendingResultChan

		// Persist parse failures for the final batch via the same path as
		// every other batch — see markUnresolvedAsFailed.
		e.markUnresolvedAsFailed(result.requestedIDs, result.bodyUpdates, result.sizes, result.consumedIDs, result.deferredIDs)

		if len(result.bodyUpdates) > 0 {
			if err := e.messageStore.UpdateBodiesBatch(result.bodyUpdates); err != nil {
				e.log.Warn().Err(err).Msg("Failed to batch update bodies (final)")
				failed += result.fetchedCount
			} else {
				fetched += result.fetchedCount
			}
		}
		if len(result.attachments) > 0 {
			if err := e.attachmentStore.CreateBatch(result.attachments); err != nil {
				e.log.Warn().Err(err).Msg("Failed to batch create attachments (final)")
			}
		}

		e.emitProgress(accountID, folderID, fetched, totalWithoutBody, "bodies")
	}

	// Release connection when done
	e.pool.Release(conn)

	// Log summary
	if failed > 0 {
		e.log.Info().
			Int("fetched", fetched).
			Int("failed", failed).
			Int("total", totalWithoutBody).
			Msg("Body fetch complete with failures (hybrid batch mode)")
	} else {
		e.log.Info().
			Int("fetched", fetched).
			Int("total", totalWithoutBody).
			Msg("Body fetch complete (hybrid batch mode)")
	}

	return nil
}

// FetchRawMessage fetches the raw RFC822 content of a message from the IMAP server.
// Uses streaming fetch internally to avoid blocking on .Collect().
func (e *Engine) FetchRawMessage(ctx context.Context, accountID, folderID string, uid uint32) ([]byte, error) {
	raw, _, err := e.FetchRawMessageWithTruncation(ctx, accountID, folderID, uid)
	return raw, err
}

// FetchMessageHeaders fetches only the RFC822 header block of a message
// (BODY.PEEK[HEADER]). Used to backfill header-derived fields on demand
// for mail synced before the List-Unsubscribe columns existed — the
// full body is never fetched for this.
func (e *Engine) FetchMessageHeaders(ctx context.Context, accountID, folderID string, uid uint32) ([]byte, error) {
	raw, _, err := e.fetchBodySection(ctx, accountID, folderID, uid, imap.PartSpecifierHeader)
	return raw, err
}

// ExtractListUnsubscribe returns the List-Unsubscribe header value and
// whether RFC 8058 one-click is advertised (a List-Unsubscribe-Post
// marker plus a header value) from raw message (or header-only) bytes.
func (e *Engine) ExtractListUnsubscribe(raw []byte) (header string, oneClick bool) {
	header = e.headerValue(raw, "List-Unsubscribe")
	post := e.headerValue(raw, "List-Unsubscribe-Post")
	oneClick = header != "" && strings.Contains(strings.ToLower(post), "one-click")
	return header, oneClick
}

// FetchRawMessageWithTruncation is FetchRawMessage plus whether the
// returned bytes were cut at the 50 MB cap (R20). The literal is read
// with a maxMessageSize+1 limit and trimmed by capRawBytes, so a message
// landing exactly on the cap is not misread as truncated. View-source
// uses this to disclose a cut source; other callers use FetchRawMessage
// and ignore the flag.
func (e *Engine) FetchRawMessageWithTruncation(ctx context.Context, accountID, folderID string, uid uint32) ([]byte, bool, error) {
	return e.fetchBodySection(ctx, accountID, folderID, uid, imap.PartSpecifierNone)
}

// fetchBodySection fetches a single BODY.PEEK[<specifier>] section of a
// message. FetchRawMessageWithTruncation is the full-message case
// (PartSpecifierNone); FetchMessageHeaders is the header-only case.
func (e *Engine) fetchBodySection(ctx context.Context, accountID, folderID string, uid uint32, specifier imap.PartSpecifier) ([]byte, bool, error) {
	// UID 0 is never a real server UID (a just-moved message has no server
	// UID yet — see GetMessageUIDAndFolder). Refuse rather than issuing a
	// fetch the server cannot answer.
	if uid == 0 {
		return nil, false, fmt.Errorf("cannot fetch raw message without a server UID")
	}

	// Get folder path
	f, err := e.folderStore.Get(folderID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get folder: %w", err)
	}
	if f == nil {
		return nil, false, fmt.Errorf("folder not found: %s", folderID)
	}

	// Get a connection from the pool
	conn, err := e.pool.GetConnection(ctx, accountID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get connection: %w", err)
	}
	defer e.pool.Release(conn)

	// Select the mailbox
	_, err = conn.Client().SelectMailbox(ctx, f.Path)
	if err != nil {
		return nil, false, fmt.Errorf("failed to select mailbox: %w", err)
	}

	// Fetch the raw message
	uidSet := imap.UIDSet{}
	uidSet.AddNum(imap.UID(uid))

	fetchOptions := &imap.FetchOptions{
		BodySection: []*imap.FetchItemBodySection{
			{
				Specifier: specifier,
				Peek:      true,
			},
		},
	}

	fetchCmd := conn.Client().RawClient().Fetch(uidSet, fetchOptions)

	// Stream the single message instead of blocking on Collect()
	var rawBytes []byte

	msg := fetchCmd.Next()
	if msg == nil {
		fetchCmd.Close()
		return nil, false, fmt.Errorf("message not found: UID %d", uid)
	}

	// Extract body section from streamed message
	for {
		item := msg.Next()
		if item == nil {
			break
		}

		if data, ok := item.(imapclient.FetchItemDataBodySection); ok {
			if data.Literal != nil {
				lr := io.LimitReader(data.Literal, maxMessageSize+1)
				rawBytes, err = io.ReadAll(lr)
				if err != nil {
					fetchCmd.Close()
					return nil, false, fmt.Errorf("failed to read message body: %w", err)
				}
				break
			}
		}
	}

	fetchCmd.Close()

	if len(rawBytes) == 0 {
		return nil, false, fmt.Errorf("message body not found: UID %d", uid)
	}

	// Trim the +1 probe byte; the flag says whether the source in hand
	// is only the first part of the message (R20).
	rawBytes, truncated := capRawBytes(rawBytes)
	return rawBytes, truncated, nil
}

// buildMessageFromStreamedData constructs a Message from streamed IMAP data.
// Used by FetchServerMessage for server search results.
// literalTruncated reports that the BODY[] literal was cut at the 50 MB
// cap before parsing (R20); it is OR-ed with the per-part truncation the
// legacy parser reports, so either cut flags the stored body partial.
func (e *Engine) buildMessageFromStreamedData(accountID, folderID string, uid imap.UID, envelope *imap.Envelope, flags []imap.Flag, rfc822Size int64, rawBytes []byte, literalTruncated bool) *message.Message {
	m := &message.Message{
		AccountID:  accountID,
		FolderID:   folderID,
		UID:        uint32(uid),
		ReceivedAt: time.Now().UTC(),
		Size:       int(rfc822Size),
	}

	// Parse envelope using shared helper
	applyEnvelopeToMessage(m, envelope)

	// Extract References and Disposition-Notification-To from raw message
	var references []string
	if len(rawBytes) > 0 {
		references = e.extractReferences(rawBytes)
		m.ReadReceiptTo = e.extractDispositionNotificationTo(rawBytes)
	}

	// Store references as JSON array
	if len(references) > 0 {
		refsJSON, _ := json.Marshal(references)
		m.References = string(refsJSON)
	}

	// Parse flags using shared helper
	applyFlagsToMessage(m, flags)

	// Parse message body
	if len(rawBytes) > 0 {
		bodyText, bodyHTML, hasAttachments, truncated := e.parseMessageBody(rawBytes)
		m.BodyText = bodyText
		m.HasAttachments = hasAttachments
		// Truncation is the OR of the per-part cap (legacy parse) and
		// the whole-message literal cap (R20): either cut means the
		// stored body is only the first part of the message.
		m.BodyTruncated = truncated || literalTruncated

		// Sanitize HTML
		if bodyHTML != "" {
			m.BodyHTML = e.sanitizer.Sanitize(bodyHTML)
		}

		// Generate snippet
		if bodyText != "" {
			m.Snippet = generateSnippet(bodyText, 200)
		} else if bodyHTML != "" {
			m.Snippet = generateSnippet(stripHTMLTags(bodyHTML), 200)
		}

		// Sync-time enrichment: the full raw message is in hand
		// (headers + body), so classification + extraction run inline.
		lu := e.headerValue(rawBytes, "List-Unsubscribe")
		post := e.headerValue(rawBytes, "List-Unsubscribe-Post")
		in := enrich.Input{
			FromEmail:       m.FromEmail,
			FromName:        m.FromName,
			Subject:         m.Subject,
			Snippet:         m.Snippet,
			BodyHead:        truncateHead(m.BodyText, 2000),
			ListUnsubscribe: lu,
			Precedence:      e.headerValue(rawBytes, "Precedence"),
		}
		if cat, ok, err := e.messageStore.GetSenderCategoryOverride(m.FromEmail); err == nil && ok {
			in.OverrideCategory, in.HasOverride = cat, true
		}
		if known, err := e.messageStore.IsKnownPersonalSender(m.FromEmail); err == nil && known {
			in.KnownPersonalSender = true
		}
		res := enrich.Enrich(in)
		m.ListUnsubscribe = res.ListUnsubscribe
		m.ListUnsubscribePost = lu != "" && strings.Contains(strings.ToLower(post), "one-click")
		m.Category = res.Category
		m.SubCategory = res.SubCategory
		m.ExtractKind = res.ExtractKind
		m.ExtractValue = res.ExtractValue
		m.ExtractRule = res.ExtractRule
	}

	return m
}
