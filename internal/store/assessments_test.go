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
			"DELETE FROM discord_bots.assessment_guilds", "DELETE FROM discord_bots.assessment_posts",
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

	if err := s.SetAssessments(ctx, "g1", true, "owner"); err != nil {
		t.Fatal(err)
	}

	if err := s.SetAssessments(ctx, "g1", true, "owner"); err != nil {
		t.Fatalf("a second on: %v", err)
	}

	if on, err := s.Assessments(ctx, "g1"); err != nil || !on {
		t.Fatalf("g1 on = %v, %v", on, err)
	}

	if gs, err := s.AssessmentGuilds(ctx); err != nil || len(gs) != 1 || gs[0] != "g1" {
		t.Fatalf("guilds = %v, %v", gs, err)
	}

	if err := s.SavePost(ctx, "g1", Post{RulingID: "r1", ThreadID: "t1", Open: true}); err != nil {
		t.Fatal(err)
	}

	if err := s.SavePost(ctx, "g1", Post{RulingID: "r1", ThreadID: "t1", Open: false}); err != nil {
		t.Fatal(err)
	}

	posts, err := s.Posts(ctx, "g1")
	if err != nil || len(posts) != 1 || posts["r1"].Open || posts["r1"].ThreadID != "t1" {
		t.Fatalf("posts = %v, %v", posts, err)
	}

	if err := s.SetAssessments(ctx, "g1", false, ""); err != nil {
		t.Fatal(err)
	}

	if on, _ := s.Assessments(ctx, "g1"); on {
		t.Fatal("g1 is still on")
	}
}
