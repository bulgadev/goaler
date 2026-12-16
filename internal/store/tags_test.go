package store

import (
	"errors"
	"testing"
)

func TestTags(t *testing.T) {
	s, us, _ := newTestStore(t)

	work, err := us.CreateTag("  Work  stuff ", "")
	if err != nil || work.Name != "Work stuff" || work.Color != "red" || work.Hidden {
		t.Fatalf("CreateTag = %+v %v", work, err)
	}
	gym, err := us.CreateTag("Gym", "")
	if err != nil || gym.Color != "blue" {
		t.Fatalf("second flag takes the next free color: %+v %v", gym, err)
	}
	if again, err := us.CreateTag("work STUFF", "blue"); err != nil || again.ID != work.ID {
		t.Fatalf("same name returns the existing flag: %+v %v", again, err)
	}
	if _, err := us.CreateTag("   ", ""); err == nil {
		t.Fatal("empty name accepted")
	}

	g, err := us.CreateGoal("Run", KindDaily, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := us.SetGoalTag(g.ID, gym.ID); err != nil {
		t.Fatal(err)
	}
	if g, _ = us.Goal(g.ID); g.TagID != gym.ID {
		t.Fatalf("TagID = %d, want %d", g.TagID, gym.ID)
	}

	if gym, err = us.UpdateTag(gym.ID, "", "teal"); err != nil || gym.Name != "Gym" || gym.Color != "teal" {
		t.Fatalf("UpdateTag keeps an empty name: %+v %v", gym, err)
	}
	if gym, err = us.UpdateTag(gym.ID, "Lift", "nope"); err != nil || gym.Name != "Lift" || gym.Color != "teal" {
		t.Fatalf("UpdateTag keeps an invalid color: %+v %v", gym, err)
	}
	if err := us.ToggleTagHidden(gym.ID); err != nil {
		t.Fatal(err)
	}
	if gym, _ = us.Tag(gym.ID); !gym.Hidden {
		t.Fatal("flag not hidden")
	}

	// Another user can neither see nor attach these flags.
	_, bob := newEncryptedUser(t, s, "bob", "", "UTC")
	bg, err := bob.CreateGoal("Bob's", KindOnce, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := bob.SetGoalTag(bg.ID, work.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign flag attached: %v", err)
	}
	if err := bob.ToggleTagHidden(work.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign flag hidden: %v", err)
	}
	if tags, _ := bob.Tags(); len(tags) != 0 {
		t.Fatalf("bob sees %d flags", len(tags))
	}

	// Deleting a flag keeps its goals, without a flag.
	if err := us.DeleteTag(gym.ID); err != nil {
		t.Fatal(err)
	}
	if g, err = us.Goal(g.ID); err != nil || g.TagID != 0 {
		t.Fatalf("goal after flag delete = %+v %v", g, err)
	}
	if err := us.SetGoalTag(g.ID, work.ID); err != nil {
		t.Fatal(err)
	}
	if err := us.SetGoalTag(g.ID, 0); err != nil {
		t.Fatal(err)
	}
	if g, _ = us.Goal(g.ID); g.TagID != 0 {
		t.Fatal("flag not cleared")
	}

	assertNoPlaintext(t, s, "Work stuff", "Lift")
}

func TestNextTagColor(t *testing.T) {
	if NextTagColor("red") != "orange" || NextTagColor("pink") != "red" || NextTagColor("?") != "red" {
		t.Fatal("NextTagColor")
	}
}
