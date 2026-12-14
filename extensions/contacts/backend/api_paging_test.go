package backend

import (
	"fmt"
	"testing"

	"github.com/absonsnet/daak/internal/contact"
	coreapi "github.com/absonsnet/daak/internal/core/api/v1"
)

// Regression tests for upstream hkdb/aerion#529: contacts "All" view paging
// stopped early and showed duplicates. The merged listing applied LIMIT /
// OFFSET to the raw record stream and only then deduped within the page, so
// a page containing cross-source duplicates came back short (the frontend
// read a short page as "no more") and a duplicate pair split across a page
// boundary was shown twice (dedupe never saw both copies).

func seedPerson(t *testing.T, store *contact.Store, id, source string, n int) {
	t.Helper()
	rec := &contact.Record{
		ID:     id,
		Source: source,
		Fn:     fmt.Sprintf("Person %03d", n),
		Emails: []contact.RecordEmail{{Email: fmt.Sprintf("person%03d@example.com", n), IsPrimary: true}},
	}
	if source == "local" {
		rec.Kind = "manual"
	}
	if err := store.UpsertRecord(rec); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
}

// pageAllLikeFrontend walks the "All" view the way the browse UI does: fixed
// page size, next offset = number of contacts shown so far, stop when a page
// comes back short.
func pageAllLikeFrontend(t *testing.T, api *API, pageSize int) []coreapi.Contact {
	t.Helper()
	var shown []coreapi.Contact
	for i := 0; i < 20; i++ {
		page, err := api.ListContacts(coreapi.ContactFilter{
			SourceID: "",
			Limit:    pageSize,
			Offset:   len(shown),
		})
		if err != nil {
			t.Fatalf("ListContacts(All, offset %d): %v", len(shown), err)
		}
		shown = append(shown, page...)
		if len(page) < pageSize {
			return shown
		}
	}
	t.Fatalf("paging did not terminate after 20 pages (%d shown)", len(shown))
	return nil
}

func assertShownExactlyOnce(t *testing.T, shown []coreapi.Contact, wantPeople int) {
	t.Helper()
	counts := make(map[string]int, len(shown))
	for _, c := range shown {
		counts[c.Name]++
	}
	for n := 0; n < wantPeople; n++ {
		name := fmt.Sprintf("Person %03d", n)
		if counts[name] != 1 {
			t.Errorf("%s shown %d times, want exactly once", name, counts[name])
		}
		delete(counts, name)
	}
	for name, n := range counts {
		// Anything left over is either a duplicate the loop above already
		// reported or a contact that should not be there at all; phone-only
		// records are checked by the caller.
		if name != "Zed Phone" {
			t.Errorf("unexpected contact %q shown %d times", name, n)
		}
	}
}

// Duplicates early in the list used to shrink the first page below the page
// size, so paging stopped with most contacts never shown.
func TestAPI_ListContacts_AllPagingDuplicatesEarlyStop(t *testing.T) {
	api, local, _ := setupAPI(t)

	const people = 250
	for n := 0; n < people; n++ {
		seedPerson(t, local, fmt.Sprintf("local-%03d", n), "local", n)
	}
	// The first 60 people also exist in a synced source: same name + email,
	// so the merged view must collapse each pair to one row.
	for n := 0; n < 60; n++ {
		seedPerson(t, local, fmt.Sprintf("carddav-%03d", n), "carddav", n)
	}
	// Two distinct phone-only contacts sharing a name must NOT collapse:
	// email-less records key by id.
	for _, id := range []string{"phone-a", "phone-b"} {
		rec := &contact.Record{
			ID:     id,
			Source: "local",
			Kind:   "manual",
			Fn:     "Zed Phone",
			Phones: []contact.RecordPhone{{Number: "+1-555-0100"}},
		}
		if err := local.UpsertRecord(rec); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	shown := pageAllLikeFrontend(t, api, 200)
	assertShownExactlyOnce(t, shown, people)
	if len(shown) != people+2 {
		t.Errorf("shown %d contacts, want %d (250 people + 2 phone-only)", len(shown), people+2)
	}
}

// The backend, not the page length, says whether more remain: hasMore /
// total / nextOffset must be right on every page, including when the total
// is an exact multiple of the page size and when a search query is applied.
func TestAPI_ListContactsPage_AllHasMoreTotalNextOffset(t *testing.T) {
	api, local, _ := setupAPI(t)

	const people = 250
	for n := 0; n < people; n++ {
		seedPerson(t, local, fmt.Sprintf("local-%03d", n), "local", n)
	}
	for n := 0; n < 60; n++ {
		seedPerson(t, local, fmt.Sprintf("carddav-%03d", n), "carddav", n)
	}

	page1, err := api.ListContactsPage(coreapi.ContactFilter{SourceID: "", Limit: 200, Offset: 0})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if len(page1.Contacts) != 200 || !page1.HasMore || page1.Total != people || page1.NextOffset != 200 {
		t.Errorf("page 1 = %d contacts, hasMore %v, total %d, nextOffset %d; want 200, true, %d, 200",
			len(page1.Contacts), page1.HasMore, page1.Total, page1.NextOffset, people)
	}

	page2, err := api.ListContactsPage(coreapi.ContactFilter{SourceID: "", Limit: 200, Offset: page1.NextOffset})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(page2.Contacts) != 50 || page2.HasMore || page2.Total != people || page2.NextOffset != people {
		t.Errorf("page 2 = %d contacts, hasMore %v, total %d, nextOffset %d; want 50, false, %d, %d",
			len(page2.Contacts), page2.HasMore, page2.Total, page2.NextOffset, people, people)
	}

	// Exact multiple of the page size: the last full page must report
	// hasMore=false (page-length guessing reported a phantom extra page).
	exact, err := api.ListContactsPage(coreapi.ContactFilter{SourceID: "", Limit: 125, Offset: 125})
	if err != nil {
		t.Fatalf("exact-multiple page: %v", err)
	}
	if len(exact.Contacts) != 125 || exact.HasMore {
		t.Errorf("exact-multiple page = %d contacts, hasMore %v; want 125, false", len(exact.Contacts), exact.HasMore)
	}

	// Search query narrows the deduped total too: "Person 00" matches
	// Person 000-009, each present in both sources.
	found, err := api.ListContactsPage(coreapi.ContactFilter{SourceID: "", Query: "Person 00", Limit: 200, Offset: 0})
	if err != nil {
		t.Fatalf("query page: %v", err)
	}
	if len(found.Contacts) != 10 || found.Total != 10 || found.HasMore {
		t.Errorf("query page = %d contacts, total %d, hasMore %v; want 10, 10, false",
			len(found.Contacts), found.Total, found.HasMore)
	}

	// Per-source (local) paging keeps working and reports hasMore exactly.
	localPage, err := api.ListContactsPage(coreapi.ContactFilter{SourceID: SourceIDLocal, Limit: 200, Offset: 0})
	if err != nil {
		t.Fatalf("local page 1: %v", err)
	}
	if len(localPage.Contacts) != 200 || !localPage.HasMore || localPage.NextOffset != 200 {
		t.Errorf("local page 1 = %d contacts, hasMore %v, nextOffset %d; want 200, true, 200",
			len(localPage.Contacts), localPage.HasMore, localPage.NextOffset)
	}
	localPage2, err := api.ListContactsPage(coreapi.ContactFilter{SourceID: SourceIDLocal, Limit: 200, Offset: localPage.NextOffset})
	if err != nil {
		t.Fatalf("local page 2: %v", err)
	}
	if len(localPage2.Contacts) != 50 || localPage2.HasMore {
		t.Errorf("local page 2 = %d contacts, hasMore %v; want 50, false", len(localPage2.Contacts), localPage2.HasMore)
	}
}

// A duplicate pair split across a page boundary used to show the person
// twice, because dedupe only ran within each page.
func TestAPI_ListContacts_AllPagingDuplicateAcrossBoundary(t *testing.T) {
	api, local, _ := setupAPI(t)

	const people = 250
	for n := 0; n < people; n++ {
		seedPerson(t, local, fmt.Sprintf("local-%03d", n), "local", n)
	}
	// Person 199 is the last row of the first 200-row page; the synced copy
	// sorts immediately after it, i.e. at the top of the second page.
	seedPerson(t, local, "carddav-199", "carddav", 199)

	shown := pageAllLikeFrontend(t, api, 200)
	assertShownExactlyOnce(t, shown, people)
	if len(shown) != people {
		t.Errorf("shown %d contacts, want %d", len(shown), people)
	}
}
