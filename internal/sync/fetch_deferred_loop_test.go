package sync

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/absonsnet/daak/internal/folder"
	imapPkg "github.com/absonsnet/daak/internal/imap"
	"github.com/absonsnet/daak/internal/message"
)

// deferredFetchServer is a minimal fake IMAP server for the body-fetch loop:
// UID 101 always returns an empty BODY[] literal (an empty fetch, which the
// engine defers without charging body_failed), UID 102 returns a normal
// message. It counts how often each UID was asked for.
type deferredFetchServer struct {
	mu        sync.Mutex
	fetchHits map[uint32]int
}

const deferredFetchGoodRaw = "From: Alice <alice@example.com>\r\n" +
	"To: me@example.com\r\n" +
	"Subject: good\r\n" +
	"Message-ID: <good-102@example.com>\r\n" +
	"Date: Sun, 14 Dec 2026 10:00:00 +0000\r\n" +
	"Content-Type: text/plain; charset=\"utf-8\"\r\n" +
	"\r\n" +
	"Hello from the good message.\r\n"

func (s *deferredFetchServer) hits(uid uint32) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetchHits[uid]
}

func (s *deferredFetchServer) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	fmt.Fprintf(conn, "* OK [CAPABILITY IMAP4rev1] fake ready\r\n")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		tag := fields[0]
		switch {
		case strings.EqualFold(fields[1], "LOGIN"):
			fmt.Fprintf(conn, "%s OK LOGIN completed\r\n", tag)
		case strings.EqualFold(fields[1], "CAPABILITY"):
			fmt.Fprintf(conn, "* CAPABILITY IMAP4rev1\r\n%s OK CAPABILITY completed\r\n", tag)
		case strings.EqualFold(fields[1], "SELECT") || strings.EqualFold(fields[1], "EXAMINE"):
			fmt.Fprintf(conn, "* 2 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n* OK [UIDNEXT 103] ok\r\n%s OK [READ-WRITE] SELECT completed\r\n", tag)
		case strings.EqualFold(fields[1], "UID") && len(fields) >= 4 && strings.EqualFold(fields[2], "FETCH"):
			uids := parseUIDSet(fields[3])
			s.mu.Lock()
			for _, uid := range uids {
				s.fetchHits[uid]++
			}
			s.mu.Unlock()
			for i, uid := range uids {
				if uid == 101 {
					// Empty fetch: the server returns the UID with a
					// zero-length body. Deferred, never charged.
					fmt.Fprintf(conn, "* %d FETCH (UID 101 RFC822.SIZE 5000 BODY[] {0}\r\n)\r\n", i+1)
				} else {
					fmt.Fprintf(conn, "* %d FETCH (UID %d RFC822.SIZE %d BODY[] {%d}\r\n%s)\r\n",
						i+1, uid, len(deferredFetchGoodRaw), len(deferredFetchGoodRaw), deferredFetchGoodRaw)
				}
			}
			fmt.Fprintf(conn, "%s OK FETCH completed\r\n", tag)
		case strings.EqualFold(fields[1], "LOGOUT"):
			fmt.Fprintf(conn, "* BYE bye\r\n%s OK LOGOUT completed\r\n", tag)
			return
		default: // NOOP and anything else
			fmt.Fprintf(conn, "%s OK completed\r\n", tag)
		}
	}
}

func parseUIDSet(set string) []uint32 {
	var uids []uint32
	for _, part := range strings.Split(set, ",") {
		if lo, hi, ok := strings.Cut(part, ":"); ok {
			loN, _ := strconv.ParseUint(lo, 10, 32)
			hiN, _ := strconv.ParseUint(hi, 10, 32)
			for n := loN; n <= hiN; n++ {
				uids = append(uids, uint32(n))
			}
			continue
		}
		n, _ := strconv.ParseUint(part, 10, 32)
		uids = append(uids, uint32(n))
	}
	return uids
}

// Upstream hkdb/aerion#482/#524: a message whose fetch is deferred (empty
// fetch here; truncated and timed-out parses behave the same) keeps
// body_failed=0 and body_fetched=0, so the candidate query returns it again
// on the very next batch iteration. Without a per-run attempted set the run
// re-fetches it for ever, as fast as the server answers. The run must
// terminate, attempt the deferred message once, fetch the other message,
// and leave the deferred one queued for the NEXT run.
func TestFetchBodiesInBackground_DeferredMessageAttemptedOncePerRun(t *testing.T) {
	_, db, msgStore, reactStore := newReactionHandleTestEngine(t)

	server := &deferredFetchServer{fetchHits: map[uint32]int{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go server.serve(conn)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)

	pool := imapPkg.NewPool(imapPkg.DefaultPoolConfig(), func(accountID string) (*imapPkg.ClientConfig, error) {
		return &imapPkg.ClientConfig{
			Host:           addr.IP.String(),
			Port:           addr.Port,
			Security:       imapPkg.SecurityNone,
			Username:       "me@example.com",
			Password:       "secret",
			ConnectTimeout: 5 * time.Second,
			ReadTimeout:    5 * time.Second,
			WriteTimeout:   5 * time.Second,
		}, nil
	})
	engine := NewEngine(pool, nil, folder.NewStore(db), msgStore, message.NewAttachmentStore(db))
	engine.reactionStore = reactStore

	seed := func(id string, uid uint32, date time.Time, size int) {
		m := &message.Message{
			ID:        id,
			AccountID: "acc-1",
			FolderID:  "folder-1",
			UID:       uid,
			MessageID: "<" + id + "@example.com>",
			FromEmail: "alice@example.com",
			FromName:  "Alice",
			Date:      date,
			Subject:   "test",
			Size:      size,
		}
		if err := msgStore.Create(m); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}
	// Deferred message is the newest, so it heads every candidate query.
	seed("msg-deferred", 101, time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC), 5000)
	seed("msg-good", 102, time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC), len(deferredFetchGoodRaw))

	// The context bounds the pre-fix infinite loop so this test fails
	// instead of hanging the suite; a correct run finishes long before it.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := engine.FetchBodiesInBackground(ctx, "acc-1", "folder-1", 0); err != nil {
		t.Fatalf("FetchBodiesInBackground: %v (deferred hits=%d, good hits=%d)",
			err, server.hits(101), server.hits(102))
	}

	if got := server.hits(101); got != 1 {
		t.Errorf("deferred UID fetched %d times in one run, want exactly 1", got)
	}
	if got := server.hits(102); got != 1 {
		t.Errorf("good UID fetched %d times in one run, want exactly 1", got)
	}

	var bodyFetched, bodyFailed int
	var bodyText string
	if err := db.QueryRow(`SELECT body_fetched, body_failed, COALESCE(body_text, '') FROM messages WHERE id = 'msg-good'`).
		Scan(&bodyFetched, &bodyFailed, &bodyText); err != nil {
		t.Fatalf("query msg-good: %v", err)
	}
	if bodyFetched != 1 || !strings.Contains(bodyText, "Hello from the good message") {
		t.Errorf("msg-good body_fetched=%d body_text=%q, want fetched with its body", bodyFetched, bodyText)
	}

	if err := db.QueryRow(`SELECT body_fetched, body_failed FROM messages WHERE id = 'msg-deferred'`).
		Scan(&bodyFetched, &bodyFailed); err != nil {
		t.Fatalf("query msg-deferred: %v", err)
	}
	if bodyFetched != 0 || bodyFailed != 0 {
		t.Errorf("msg-deferred body_fetched=%d body_failed=%d, want 0/0 (deferred, not charged)", bodyFetched, bodyFailed)
	}

	// Still a candidate for the next run, and the next run attempts it
	// exactly once more.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	if err := engine.FetchBodiesInBackground(ctx2, "acc-1", "folder-1", 0); err != nil {
		t.Fatalf("second FetchBodiesInBackground: %v", err)
	}
	if got := server.hits(101); got != 2 {
		t.Errorf("deferred UID fetched %d times across two runs, want 2 (once per run)", got)
	}
	if got := server.hits(102); got != 1 {
		t.Errorf("good UID fetched %d times across two runs, want 1", got)
	}
}

// The batch builder must skip this run's attempted/deferred IDs and still
// reach fetchable candidates behind them; when every candidate is skipped
// it selects nothing, which is what ends the run.
func TestSelectBodyBatch_SkipsAttempted(t *testing.T) {
	candidates := []message.MessageWithSize{
		{ID: "deferred-1", Size: 1000},
		{ID: "deferred-2", Size: 1000},
		{ID: "fresh-1", Size: 1000},
		{ID: "fresh-2", Size: 1000},
	}
	skip := map[string]bool{"deferred-1": true, "deferred-2": true}

	got := selectBodyBatch(candidates, skip, bodyBatchMaxMessages, bodyBatchMaxBytes)
	if len(got) != 2 || got[0] != "fresh-1" || got[1] != "fresh-2" {
		t.Fatalf("selectBodyBatch = %v, want [fresh-1 fresh-2]", got)
	}

	skip["fresh-1"] = true
	skip["fresh-2"] = true
	if got := selectBodyBatch(candidates, skip, bodyBatchMaxMessages, bodyBatchMaxBytes); len(got) != 0 {
		t.Fatalf("selectBodyBatch with everything attempted = %v, want empty", got)
	}
}

// markUnresolvedAsFailed must report which IDs remain body-fetch candidates
// (deferred ones), so the run can skip them until the next run; charged and
// resolved IDs must not be reported.
func TestMarkUnresolvedAsFailed_ReportsStillCandidates(t *testing.T) {
	engine, _, msgStore, _ := newReactionHandleTestEngine(t)
	seedHandleTestMessage(t, msgStore, "orig-1", "<still-1@example.com>", "", "alice@example.com", "Alice")
	seedHandleTestMessage(t, msgStore, "orig-2", "<still-2@example.com>", "", "alice@example.com", "Alice")

	still := engine.markUnresolvedAsFailed(
		[]string{"orig-1", "orig-2"},
		[]message.BodyUpdate{{MessageID: "orig-2", BodyText: "usable"}},
		map[string]fetchedSize{
			// Truncated-looking fetch for orig-1: deferred.
			"orig-1": {received: 1000, reported: 50000},
			"orig-2": {received: 5000, reported: 5000},
		},
		nil,
		nil,
	)
	if len(still) != 1 || still[0] != "orig-1" {
		t.Fatalf("still candidates = %v, want [orig-1]", still)
	}
}
