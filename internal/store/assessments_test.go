package store

import (
	"context"
	"os"
	"testing"
)

// testStore returns a store on BOTS_TEST_DATABASE_URL, a database with
// db/schema.hcl applied. It empties the assessments tables. Without the
// variable the test skips.
func testStore(t *testing.T) *Store {
	t.Helper()

	url := os.Getenv("BOTS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BOTS_TEST_DATABASE_URL is not set")
	}

	s, err := Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}

	empty := func() {
		for _, q := range []string{
			"DELETE FROM discord_bots.assessment_posts",
		} {
			if _, err := s.db.Exec(context.Background(), q); err != nil {
				t.Fatal(err)
			}
		}
	}

	empty()
	t.Cleanup(func() {
		empty()
		s.Close()
	})

	return s
}

func TestAssessmentsStore(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	if err := s.SavePost(ctx, "g1", Post{RulingID: "r1", ThreadID: "t1", Open: true}); err != nil {
		t.Fatal(err)
	}

	// A new thread of the same ruling replaces the row.
	if err := s.SavePost(ctx, "g1", Post{
		RulingID: "r1",
		ThreadID: "t2",
		Open:     false,
		Revision: 2,
		Digest:   "d2",
		Pinned:   true,
		Format:   2,
		DiffID:   "m1",
		NoteID:   "m2",
	}); err != nil {
		t.Fatal(err)
	}

	posts, err := s.Posts(ctx, "g1")
	if err != nil || len(posts) != 1 || posts["r1"].Open || posts["r1"].ThreadID != "t2" ||
		posts["r1"].Revision != 2 || posts["r1"].Digest != "d2" || !posts["r1"].Pinned ||
		posts["r1"].Format != 2 || posts["r1"].DiffID != "m1" || posts["r1"].NoteID != "m2" {
		t.Fatalf("posts = %v, %v", posts, err)
	}
}
