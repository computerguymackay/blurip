package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/computerguymackay/blurip/internal/config"
	"github.com/computerguymackay/blurip/internal/drive"
	"github.com/computerguymackay/blurip/internal/store"
)

// b under Change goes back to the summary with the plan as it was.
func TestBoxSetBackFromChange(t *testing.T) {
	ctx := context.Background()
	h := newSplitHarness(t)
	// split as guessed, confirm; Change; wrong show name; b; rip; not foreign.
	out := h.disc("SPACED_S1_D1", "\n\n\n2\nWrong Show\nb\n\n\n")
	for _, want := range []string{"(Answer b to go back, or s to skip this disc.)", "Back to the summary: nothing was changed.",
		"Yes, rip as Spaced S01E01–S01E07", "queued for encoding: 7 encodes"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, ok, _ := h.store.FindBoxSet(ctx, "Wrong Show", 1); ok {
		t.Error("the abandoned change was saved")
	}
}

// b at the summary starts the disc's questions again.
func TestBoxSetBackFromSummary(t *testing.T) {
	ctx := context.Background()
	h := newSplitHarness(t)
	// split as guessed, confirm; b at the summary; this time 1 episode; rip; not foreign.
	out := h.disc("SPACED_S1_D1", "\n\n\nb\n\n1\n\n\n")
	if !strings.Contains(out, "Starting this disc's questions again.") || strings.Count(out, "How many episodes are in title 2") != 2 {
		t.Errorf("not asked again:\n%s", out)
	}
	if b, _, _ := h.store.FindBoxSet(ctx, "Spaced", 1); b.NextEpisode != 2 {
		t.Errorf("next episode = %d, want 2 (ripped as one episode)", b.NextEpisode)
	}
}

// s skips the disc, even at the last question, and saves no numbering.
func TestBoxSetSkipKey(t *testing.T) {
	ctx := context.Background()
	for name, answers := range map[string]string{
		"first question": "s\n",
		"under change":   "\n\n\n2\nSpaced\ns\n",
		"foreign show":   "\n\n\n\ns\n",
	} {
		t.Run(name, func(t *testing.T) {
			h := newSplitHarness(t)
			out := h.disc("SPACED_S1_D1", answers)
			if !strings.Contains(out, "skipped at your request") {
				t.Errorf("not skipped:\n%s", out)
			}
			if _, ok, _ := h.store.FindBoxSet(ctx, "Spaced", 1); ok {
				t.Error("the skipped disc's numbering was saved")
			}
			if es, _ := h.store.Encodes(ctx); len(es) != 0 {
				t.Errorf("queued: %+v", es)
			}
			if _, err := os.Stat(filepath.Join(h.sess.cfg.OutputDir, "Spaced")); err == nil {
				t.Error("ripped")
			}
			if h.history(t)[0].Status != "skipped" {
				t.Errorf("job = %+v", h.history(t)[0])
			}
		})
	}
}

// A show called "s" can still be typed, in quotes.
func TestBoxSetQuotedShowName(t *testing.T) {
	ctx := context.Background()
	h := newSplitHarness(t)
	h.disc("SPACED_S1_D1", "2\n's'\n\n\n\n\n\n\n")
	if _, ok, _ := h.store.FindBoxSet(ctx, "s", 1); !ok {
		t.Error("no box set called s")
	}
}

// Films in "ask every time" mode: b starts the questions again, s skips.
func TestFilmAskModeBackAndSkip(t *testing.T) {
	// disc 1: choose titles, b, main, default name; disc 2 (ripped before): s.
	h := newHarness(t, mkvOK, "2\nb\n\n\n"+"s\n")
	h.sess.cfg.RipMode = config.RipAsk
	ctx := context.Background()
	if err := h.sess.handleDisc(ctx, "/dev/sr1"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.out.String(), "Starting this disc's questions again.") {
		t.Errorf("b didn't go back:\n%s", h.out)
	}
	h.drive.status = drive.DiscOK
	if err := h.sess.handleDisc(ctx, "/dev/sr1"); err != nil {
		t.Fatal(err)
	}
	jobs := h.history(t)
	if len(jobs) != 2 || jobs[1].Status != store.StatusSucceeded || jobs[0].Status != store.StatusSkipped {
		t.Errorf("jobs = %+v", jobs)
	}
}

// In box-set mode with -Q, a disc you say is a film is ripped and queued
// as a film: to the films folder, asked whether it's foreign.
func TestBoxSetFilmQueued(t *testing.T) {
	ctx := context.Background()
	h := newSplitHarness(t)
	out := h.disc("WILD_CARD", "y\n\n\n")
	if !strings.Contains(out, "Is Wild Card a foreign film?") {
		t.Errorf("not asked whether it's foreign:\n%s", out)
	}
	es, _ := h.store.Encodes(ctx)
	if len(es) != 1 || es[0].DestDir != h.sess.cfg.MoviesDir || es[0].Chapters != "" ||
		es[0].SourcePath != filepath.Join(h.sess.cfg.OutputDir, "Wild Card", "Wild Card.mkv") {
		t.Errorf("queue = %+v", es)
	}
	if bs, _ := h.store.BoxSets(ctx); len(bs) != 0 {
		t.Errorf("box sets = %+v", bs)
	}
}

// A disc whose one long title may be several episodes: the show is asked
// first, then the split, once; changing the name at the summary doesn't
// ask the split again.
func TestSplitDiscShowFirst(t *testing.T) {
	ctx := context.Background()
	h := newSplitHarness(t)
	// Change the show: Angry Kid, season 1, first episode 1; split as
	// guessed, confirm; at the summary change the first episode to 5; rip;
	// not foreign.
	out := h.disc("SPACED_S1_D1", "2\nAngry Kid\n1\n1\n\n\n2\n\n\n5\n\n\n")
	show := strings.Index(out, "Is that the right show, season and first episode?")
	split := strings.Index(out, "How many episodes are in title 2")
	if show < 0 || split < show {
		t.Errorf("the show wasn't asked before the split:\n%s", out)
	}
	if n := strings.Count(out, "How many episodes are in title 2"); n != 1 {
		t.Errorf("split asked %d times:\n%s", n, out)
	}
	for _, want := range []string{"Show: Spaced, season 1, starting at episode 1 (S01E01)", "2) Change the show, season or first episode",
		"3) Change the titles or how title 2 splits into episodes", "Yes, rip as Angry Kid S01E05–S01E11"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if b, ok, _ := h.store.FindBoxSet(ctx, "Angry Kid", 1); !ok || b.NextEpisode != 12 {
		t.Errorf("box set = %+v, %v", b, ok)
	}
}
