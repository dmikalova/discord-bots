package cards

import (
	"testing"

	"github.com/dmikalova/keyforge-data/card"
)

func snapshot() *Snapshot {
	return NewSnapshot(&card.Dataset{
		Version: "v1",
		Labels:  map[string]map[string]string{"houses": {"dis": "Dis"}},
		Cards: []card.Card{
			{
				ID:     "anger-brobnar",
				Title:  "Anger",
				Folded: "anger",
				House:  "brobnar",
				Type:   "action",
			},
			{ID: "angered-loc", Title: "Angered Loc", Folded: "angered loc"},
			{
				ID:     "bad-penny-shadows",
				Title:  "Bad Penny",
				Folded: "bad penny",
				House:  "shadows",
				Type:   "creature",
				Printings: []card.Printing{
					{Set: "cota", Number: "260", Image: "en/cota/260.webp"},
				},
			},
			{ID: "danger-x", Title: "Danger Zone", Folded: "danger zone", Aliases: []string{"dz"}},
		},
	})
}

func TestFind(t *testing.T) {
	s := snapshot()
	cases := map[string]string{
		"Anger":     "anger-brobnar",
		"ANGER":     "anger-brobnar",
		"angere":    "angered-loc",
		"penny":     "bad-penny-shadows",
		"dz":        "danger-x",
		"nothing!!": "",
	}

	for in, want := range cases {
		c, ok := s.Find(in)
		if want == "" {
			if ok {
				t.Errorf("Find(%q) = %s, want no card", in, c.ID)
			}

			continue
		}

		if !ok || c.ID != want {
			t.Errorf("Find(%q) = %v, want %s", in, c, want)
		}
	}
}

func TestMatchSkipsMiddle(t *testing.T) {
	s := snapshot()

	if c, ok := s.Match("anger"); !ok || c.ID != "anger-brobnar" {
		t.Fatalf("Match(anger) = %v", c)
	}

	if c, ok := s.Match("penny"); ok {
		t.Fatalf("Match(penny) = %s, want no match in the middle of a title", c.ID)
	}

	if _, ok := s.Match("an"); ok {
		t.Fatal("Match(an) matched a 2-letter name")
	}
}

func TestSearchOrder(t *testing.T) {
	got := snapshot().Search("anger", 5)
	if len(got) != 3 || got[0].ID != "anger-brobnar" || got[1].ID != "angered-loc" ||
		got[2].ID != "danger-x" {
		t.Fatalf("Search(anger) = %v", got)
	}
}

func TestEmbed(t *testing.T) {
	s := snapshot()
	c, _ := s.Find("Bad Penny")

	e := Embed(s, c, nil)
	if e.Title != "Bad Penny" || e.URL != GalleryURL+"bad-penny-shadows" {
		t.Fatalf("embed = %+v", e)
	}

	if e.Image == nil || e.Image.URL != card.ImageBase+"en/cota/260.webp" {
		t.Fatalf("image = %+v", e.Image)
	}

	if e.Footer == nil || e.Footer.Text != "Creature" {
		t.Fatalf("footer = %+v", e.Footer)
	}
}
