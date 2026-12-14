package store

import (
	"context"
	"errors"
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

	if err := s.SavePost(ctx, "g1", Post{
		RulingID: "r1",
		ThreadID: "t1",
		Open:     false,
		Revision: 2,
		Digest:   "d2",
		Pinned:   true,
		Step:     "editor",
	}); err != nil {
		t.Fatal(err)
	}

	posts, err := s.Posts(ctx, "g1")
	if err != nil || len(posts) != 1 || posts["r1"].Open || posts["r1"].ThreadID != "t1" ||
		posts["r1"].Revision != 2 || posts["r1"].Digest != "d2" || !posts["r1"].Pinned ||
		posts["r1"].Step != "editor" {
		t.Fatalf("posts = %v, %v", posts, err)
	}

	g, p, err := s.PostByThread(ctx, "t1")
	if err != nil || g != "g1" || p.RulingID != "r1" || p.Step != "editor" {
		t.Fatalf("post by thread = %s %+v, %v", g, p, err)
	}

	if _, _, err := s.PostByThread(ctx, "t9"); !errors.Is(err, ErrNoPost) {
		t.Fatalf("no post: %v", err)
	}
}
