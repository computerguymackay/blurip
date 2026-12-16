package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/computerguymackay/blurip/internal/config"
	"github.com/computerguymackay/blurip/internal/drive"
	"github.com/computerguymackay/blurip/internal/prompt"
	"github.com/computerguymackay/blurip/internal/store"
)

// queueing turns on -Q, with the foreign-language question answered.
func (h *fixHarness) queueing() {
	h.sess.queue = true
	h.store.SetShowAllTracks(context.Background(), "Friends", false)
}

// fixHarness rips box set discs from fakeBoxSetMakeMKV (titles 1–3 are
// episodes, title 4 a short extra), with a terminal and a shows folder.
type fixHarness struct {
	*harness
	t      *testing.T
	labels string
}

func newFixHarness(t *testing.T) *fixHarness {
	h := newHarness(t, mkvOK, "")
	h.sess.canAsk = true
	dir := t.TempDir()
	h.sess.cfg.MakeMKVCon = fakeBoxSetMakeMKV(t, dir)
	h.sess.cfg.ShowsDir = t.TempDir()
	h.sess.boxSet = &boxSetState{}
	return &fixHarness{harness: h, t: t, labels: dir}
}

// disc puts in the disc labelled label and answers the questions.
func (h *fixHarness) disc(label, answers string) (string, error) {
	h.t.Helper()
	os.WriteFile(filepath.Join(h.labels, "sr1"), []byte(label), 0o644)
	h.out.Reset()
	h.sess.ask = prompt.NewPrompter(strings.NewReader(answers), h.out)
	h.drive.status = drive.DiscOK
	err := h.sess.handleDisc(context.Background(), "/dev/sr1")
	return h.out.String(), err
}

func (h *fixHarness) mustDisc(label, answers string) string {
	h.t.Helper()
	out, err := h.disc(label, answers)
	if err != nil {
		h.t.Fatalf("%s: %v\n%s", label, err, out)
	}
	return out
}

func (h *fixHarness) season() string {
	return filepath.Join(h.sess.cfg.OutputDir, "Friends", "Season 01")
}

func (h *fixHarness) shows() string {
	return filepath.Join(h.sess.cfg.ShowsDir, "Friends", "Season 01")
}

// files lists "name=content" for every file in dir.
func files(t *testing.T, dir string) string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out = append(out, strings.TrimPrefix(e.Name(), "Friends - ")+"="+string(b))
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// encoded pretends the queue entry for episode code was encoded: its
// file (and a subtitle beside it) is in the shows folder.
func (h *fixHarness) encoded(code string) store.Encode {
	h.t.Helper()
	ctx := context.Background()
	src := filepath.Join(h.season(), "Friends - "+code+".mkv")
	es, err := h.store.EncodesForSource(ctx, src)
	if err != nil || len(es) != 1 {
		h.t.Fatalf("encodes for %s: %v, %v", code, es, err)
	}
	e := es[0]
	os.MkdirAll(h.shows(), 0o755)
	out := filepath.Join(h.shows(), "Friends - "+code+".mp4")
	os.WriteFile(out, []byte("enc "+code), 0o644)
	os.WriteFile(filepath.Join(h.shows(), "Friends - "+code+".en.srt"), []byte("srt "+code), 0o644)
	e.Status, e.OutputPath, e.FinishedAt = store.EncodeDone, out, time.Now()
	if err := h.store.FinishEncode(ctx, e); err != nil {
		h.t.Fatal(err)
	}
	return e
}

func (h *fixHarness) discID(label string) int64 {
	h.t.Helper()
	for _, j := range h.history(h.t) {
		if j.DiscName == strings.ReplaceAll(label, "_", " ") || strings.Contains(j.DiscName, label) {
			return j.DiscID
		}
	}
	h.t.Fatalf("no job for %s", label)
	return 0
}

func episodesOf(t *testing.T, s *store.Store, discID int64) string {
	t.Helper()
	d, ok, err := s.EpisodesForDisc(context.Background(), discID)
	if err != nil || !ok {
		t.Fatalf("EpisodesForDisc: %v %v", ok, err)
	}
	var out []string
	for _, e := range d.Episodes {
		out = append(out, strings.Join([]string{itoa(e.TitleID), itoa(e.Episode)}, ":"))
	}
	return strings.Join(out, " ")
}

func itoa(n int) string { return strconv.Itoa(n) }

// The extra was ripped as an episode and an episode missed; fixing the
// disc rips only the missed one, deletes the extra and leaves the next
// disc alone (the count is the same).
func TestFixDiscSwapExtraForEpisode(t *testing.T) {
	h := newFixHarness(t)
	h.queueing()
	h.mustDisc("FRIENDS_S1_D1", "2\n\n\n\n1,2,4\n") // Change: titles 1, 2 and the extra
	h.mustDisc("FRIENDS_S1_D2", "\n")
	h.encoded("S01E03")

	out := h.mustDisc("FRIENDS_S1_D1", "3\n\n1,2,3\ny\n")
	for _, want := range []string{"was ripped on", "title 4", "→ S01E03  rip ✓  encoded ✓", "Skip it",
		"S01E01  title 1", "unchanged", "S01E03  title 3", "rip now",
		"delete  title 4", "(was S01E03)", "Later discs: no change"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if got := files(t, h.season()); got != "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title3 S01E04.mkv=title1 S01E05.mkv=title2 S01E06.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	if got := files(t, h.shows()); got != "" {
		t.Errorf("the extra's encode wasn't deleted: %s", got)
	}
	if got := episodesOf(t, h.store, h.discID("S1 D1")); got != "1:1 2:2 3:3" {
		t.Errorf("numbering: %s", got)
	}
	b, _, _ := h.store.FindBoxSet(context.Background(), "Friends", 1)
	if b.NextEpisode != 7 {
		t.Errorf("next episode = %d", b.NextEpisode)
	}
	// The new episode is queued; the extra's finished encode is history.
	es, _ := h.store.EncodesForSource(context.Background(), filepath.Join(h.season(), "Friends - S01E03.mkv"))
	if len(es) != 2 || es[0].Status != store.EncodeDone || es[1].Status != store.EncodeWaiting {
		t.Errorf("queue: %+v", es)
	}
	j := h.history(t)[0]
	if j.Status != store.StatusSucceeded || !strings.Contains(j.Note, "title 3 ripped as S01E03") || !strings.Contains(j.Note, "S01E03 (title 4) deleted") {
		t.Errorf("job: %+v", j)
	}
}

// A missed episode makes the disc one longer: every later episode moves
// on by one (rips, encoded files, subtitles and queue entries).
func TestFixDiscShiftsLaterEpisodes(t *testing.T) {
	h := newFixHarness(t)
	h.queueing()
	h.mustDisc("FRIENDS_S1_D1", "2\n\n\n\n1,2\n") // title 3 missed
	h.mustDisc("FRIENDS_S1_D2", "\n")             // S01E03–S01E05
	done := h.encoded("S01E03")

	out := h.mustDisc("FRIENDS_S1_D1", "3\n\n1,2,3\ny\n")
	if !strings.Contains(out, "Later discs: S01E03–S01E05 become S01E04–S01E06") {
		t.Errorf("plan:\n%s", out)
	}
	if got := files(t, h.season()); got != "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title3 S01E04.mkv=title1 S01E05.mkv=title2 S01E06.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	if got := files(t, h.shows()); got != "S01E04.en.srt=srt S01E03 S01E04.mp4=enc S01E03" {
		t.Errorf("encodes: %s", got)
	}
	e, _ := h.store.GetEncode(context.Background(), done.ID)
	if e.SourcePath != filepath.Join(h.season(), "Friends - S01E04.mkv") || e.OutputPath != filepath.Join(h.shows(), "Friends - S01E04.mp4") ||
		e.Title != "Friends - S01E04" || e.DestName != filepath.Join("Friends", "Season 01", "Friends - S01E04") {
		t.Errorf("encode entry: %+v", e)
	}
	waiting, _ := h.store.EncodesForSource(context.Background(), filepath.Join(h.season(), "Friends - S01E06.mkv"))
	if len(waiting) != 1 || waiting[0].Title != "Friends - S01E06" || waiting[0].Status != store.EncodeWaiting {
		t.Errorf("waiting entry for the old S01E05: %+v", waiting)
	}
	if got := episodesOf(t, h.store, h.discID("S1 D2")); got != "1:4 2:5 3:6" {
		t.Errorf("disc 2 numbering: %s", got)
	}
	b, _, _ := h.store.FindBoxSet(context.Background(), "Friends", 1)
	if b.NextEpisode != 7 {
		t.Errorf("next episode = %d", b.NextEpisode)
	}

	// And the next new disc carries on after it.
	if out := h.mustDisc("FRIENDS_S1_D3", "\n"); !strings.Contains(out, "Friends S01E07–S01E09") {
		t.Errorf("disc 3:\n%s", out)
	}
}

// Titles in the wrong order are swapped by renaming; nothing is ripped.
func TestFixDiscReorder(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	out := h.mustDisc("FRIENDS_S1_D1", "3\n\n2,1,3\ny\n")
	if !strings.Contains(out, "rename (was S01E02)") || strings.Contains(out, "rip now") {
		t.Errorf("plan:\n%s", out)
	}
	if got := files(t, h.season()); got != "S01E01.mkv=title2 S01E02.mkv=title1 S01E03.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	if j := h.history(t)[0]; j.RipsAtOnce != 0 || j.BytesWritten != 0 {
		t.Errorf("something was ripped: %+v", j)
	}
}

// A failed rip changes nothing.
func TestFixDiscRipFails(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "2\n\n\n\n1,2\n")
	h.mustDisc("FRIENDS_S1_D2", "\n")
	before := files(t, h.season())
	t.Setenv("FAIL_MKV", "1")
	if _, err := h.disc("FRIENDS_S1_D1", "3\n\n1,2,3\ny\n"); !errors.Is(err, errRipFailed) {
		t.Fatalf("err = %v", err)
	}
	if got := files(t, h.season()); got != before {
		t.Errorf("files changed:\n%s\n%s", before, got)
	}
	if got := episodesOf(t, h.store, h.discID("S1 D2")); got != "1:3 2:4 3:5" {
		t.Errorf("disc 2 renumbered: %s", got)
	}
	if j := h.history(t)[0]; j.Status != store.StatusFailed || !strings.Contains(j.FailureReason, "nothing was renamed or deleted") {
		t.Errorf("job: %+v", j)
	}
}

// Ripping the whole disc again replaces the rips (no "(2)" copies) and
// doesn't queue an episode twice.
func TestFixDiscRipAgain(t *testing.T) {
	h := newFixHarness(t)
	h.queueing()
	h.mustDisc("FRIENDS_S1_D1", "\n")
	h.encoded("S01E01")
	os.WriteFile(filepath.Join(h.season(), "Friends - S01E02.mkv"), []byte("damaged"), 0o644)
	h.mustDisc("FRIENDS_S1_D1", "2\n")
	if got := files(t, h.season()); got != "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	all, _ := h.store.Encodes(context.Background())
	if len(all) != 4 { // 3 first time (1 done) + S01E01 again
		t.Errorf("queue: %+v", all)
	}
}

// Skip is the default; without -B a box set disc is skipped with a hint;
// a disc left in the drive (not ejected) gets no menu.
func TestFixDiscSkips(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	if out := h.mustDisc("FRIENDS_S1_D1", "\n"); !strings.Contains(out, "skipped at your request") {
		t.Errorf("default:\n%s", out)
	}

	h.sess.boxSet = nil
	if out := h.mustDisc("FRIENDS_S1_D1", ""); !strings.Contains(out, "use blurip -B") || strings.Contains(out, "What now?") {
		t.Errorf("without -B:\n%s", out)
	}
	h.sess.boxSet = &boxSetState{}

	// The eject fails: the disc is recorded as left in the drive.
	h.drive.ejectErr = errors.New("jammed")
	h.mustDisc("FRIENDS_S1_D1", "\n")
	h.drive.ejectErr = nil
	if out := h.mustDisc("FRIENDS_S1_D1", ""); !strings.Contains(out, "still in the drive") || strings.Contains(out, "What now?") {
		t.Errorf("left in the drive:\n%s", out)
	}
	// That eject worked, so put back in, it gets the menu again.
	if out := h.mustDisc("FRIENDS_S1_D1", "\n"); !strings.Contains(out, "What now?") {
		t.Errorf("after an eject:\n%s", out)
	}
}

// fixWithoutDisc runs blurip boxset fix with these answers.
func (h *fixHarness) fixWithoutDisc(answers string, args ...string) (string, error) {
	h.t.Helper()
	ctx := context.Background()
	if err := config.Save(ctx, h.store, h.sess.cfg); err != nil {
		h.t.Fatal(err)
	}
	var out strings.Builder
	err := boxSetFix(ctx, h.store.Path(), args, strings.NewReader(answers), &out, false, true)
	return out.String(), err
}

// Without the disc: the encoded episodes (rips deleted) are put in the
// right order by renaming.
func TestBoxSetFixReorderWithoutDisc(t *testing.T) {
	h := newFixHarness(t)
	h.queueing()
	h.mustDisc("FRIENDS_S1_D1", "\n")
	h.mustDisc("FRIENDS_S1_D2", "\n")
	for _, c := range []string{"S01E01", "S01E02", "S01E03"} {
		h.encoded(c)
		os.Remove(filepath.Join(h.season(), "Friends - "+c+".mkv"))
	}
	out, err := h.fixWithoutDisc("\n2,1,3\ny\n", "friends", "1", "1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"→ S01E01  rip –  encoded ✓", "S01E01  title 2", "rename (was S01E02)", "Later discs: no change", "S01E01 renamed S01E02"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	got := files(t, h.shows())
	want := "S01E01.en.srt=srt S01E02 S01E01.mp4=enc S01E02 S01E02.en.srt=srt S01E01 S01E02.mp4=enc S01E01 S01E03.en.srt=srt S01E03 S01E03.mp4=enc S01E03"
	if got != want {
		t.Errorf("encodes:\n%s\nwant\n%s", got, want)
	}
	if got := episodesOf(t, h.store, h.discID("S1 D1")); got != "2:1 1:2 3:3" {
		t.Errorf("numbering: %s", got)
	}
	if j := h.history(t)[0]; j.Status != store.StatusSucceeded || !strings.HasPrefix(j.Note, "fixed:") {
		t.Errorf("job: %+v", j)
	}
}

// Without the disc: an extra is deleted and the next disc moves back.
func TestBoxSetFixDropExtraWithoutDisc(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "2\n\n\n\n1,2,4\n") // the extra as S01E03
	h.mustDisc("FRIENDS_S1_D2", "\n")               // S01E04–S01E06
	// No disc number: asked which.
	out, err := h.fixWithoutDisc("1\n1\n\n1,2\ny\n", "Friends", "1") // a disc; disc 1; …
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "Which disc of Friends season 1?") || !strings.Contains(out, "S01E04–S01E06 become S01E03–S01E05") {
		t.Errorf("output:\n%s", out)
	}
	if got := files(t, h.season()); got != "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title1 S01E04.mkv=title2 S01E05.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	b, _, _ := h.store.FindBoxSet(context.Background(), "Friends", 1)
	if b.NextEpisode != 6 {
		t.Errorf("next episode = %d", b.NextEpisode)
	}
}

// A title with nothing left has to be ripped: that needs the disc.
func TestBoxSetFixNeedsDisc(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	os.Remove(filepath.Join(h.season(), "Friends - S01E02.mkv"))
	before := files(t, h.season())
	out, err := h.fixWithoutDisc("\n2,1,3\n", "Friends", "1", "1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "title 2 has no rip or encoded file left") || strings.Contains(out, "Go ahead?") {
		t.Errorf("output:\n%s", out)
	}
	if got := files(t, h.season()); got != before {
		t.Errorf("files changed: %s", got)
	}

	if _, err := h.fixWithoutDisc("", "Friends", "1", "7"); err == nil || !strings.Contains(err.Error(), "has no disc 7") {
		t.Errorf("unknown disc: %v", err)
	}
	if _, err := h.fixWithoutDisc("", "Nope", "1"); err == nil {
		t.Error("unknown box set accepted")
	}
	lock, err := store.AcquireLock(h.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, err := h.fixWithoutDisc("", "Friends", "1", "1"); err == nil || !strings.Contains(err.Error(), "stop blurip") {
		t.Errorf("while blurip runs: %v", err)
	}
}

// A gap between two discs (E04–E05 missing) is offered to be closed,
// from either side; closing it renumbers the later disc's files.
func TestBoxSetFixClosesGap(t *testing.T) {
	for _, tc := range []struct{ disc, wantMsg string }{
		{"1", "S01E04–S01E05 are missing: this disc ends at S01E03 and the disc after starts at S01E06"},
		{"2", "S01E04–S01E05 are missing: the disc before ends at S01E03 and this one starts at S01E06"},
	} {
		t.Run("disc"+tc.disc, func(t *testing.T) {
			h := newFixHarness(t)
			ctx := context.Background()
			h.mustDisc("FRIENDS_S1_D1", "\n") // S01E01–S01E03
			if err := h.store.SetBoxSetProgress(ctx, "Friends", 1, 6, -1, time.Now()); err != nil {
				t.Fatal(err)
			}
			h.mustDisc("FRIENDS_S1_D2", "\n") // S01E06–S01E08
			out, err := h.fixWithoutDisc("y\n\n\ny\n", "Friends", "1", tc.disc)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !strings.Contains(out, tc.wantMsg) {
				t.Errorf("output:\n%s", out)
			}
			want := "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title3 S01E04.mkv=title1 S01E05.mkv=title2 S01E06.mkv=title3"
			if got := files(t, h.season()); got != want {
				t.Errorf("rips: %s", got)
			}
			b, _, _ := h.store.FindBoxSet(ctx, "Friends", 1)
			discs, _ := h.store.BoxSetDiscs(ctx, b.ID)
			if len(discs) != 2 || discs[1].First != 4 || discs[1].Episodes != 3 {
				t.Errorf("discs: %+v", discs)
			}
			if b.NextEpisode != 7 {
				t.Errorf("next episode = %d", b.NextEpisode)
			}
		})
	}
}

// Leaving the gap alone changes nothing.
func TestBoxSetFixKeepsGap(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	h.store.SetBoxSetProgress(context.Background(), "Friends", 1, 6, -1, time.Now())
	h.mustDisc("FRIENDS_S1_D2", "\n")
	before := files(t, h.season())
	out, err := h.fixWithoutDisc("n\n\n\n", "Friends", "1", "2")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "nothing to change") || files(t, h.season()) != before {
		t.Errorf("output:\n%s\nfiles: %s", out, files(t, h.season()))
	}
}

// Choosing to rip a done disc again while another drive's disc is being
// numbered (holding the box set lock, waiting to ask its questions) must
// not deadlock.
func TestRipAgainWhileAnotherDiscIsNumbered(t *testing.T) {
	for _, answer := range []string{"2\n", "1\n"} { // rip it again; skip it
		t.Run(strings.TrimSpace(answer), func(t *testing.T) { doneDiscWhileAnotherIsNumbered(t, answer) })
	}
}

func doneDiscWhileAnotherIsNumbered(t *testing.T, answer string) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	var askMu sync.Mutex
	other := make(chan struct{})
	h.sess.askLock = func() func() {
		askMu.Lock()
		held := make(chan struct{})
		go func() { // the other drive's disc
			defer close(other)
			h.sess.boxSet.mu.Lock()
			close(held)
			askMu.Lock() // its questions wait for this disc's
			askMu.Unlock()
			h.sess.boxSet.mu.Unlock()
		}()
		<-held
		return askMu.Unlock
	}
	done := make(chan error, 1)
	go func() { _, err := h.disc("FRIENDS_S1_D1", answer); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("deadlocked after answering %q", answer)
	}
	<-other
}

// Renaming a season (without the disc) moves every episode's rips,
// encoded files and queue entries, and the box set, to the new name.
func TestBoxSetRenameSeason(t *testing.T) {
	h := newFixHarness(t)
	h.queueing()
	ctx := context.Background()
	h.mustDisc("FRIENDS_S1_D1", "\n") // S01E01–S01E03
	h.mustDisc("FRIENDS_S1_D2", "\n") // S01E04–S01E06
	h.encoded("S01E02")
	out, err := h.fixWithoutDisc("2\nFriends\n2\ny\n", "Friends", "1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"Friends season 1 → Friends season 2", "6 episodes", "renamed Friends season 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(h.season()); !os.IsNotExist(err) {
		t.Errorf("old rip folder still there: %s", files(t, h.season()))
	}
	newRips := filepath.Join(h.sess.cfg.OutputDir, "Friends", "Season 02")
	if got := files(t, newRips); got != "S02E01.mkv=title1 S02E02.mkv=title2 S02E03.mkv=title3 S02E04.mkv=title1 S02E05.mkv=title2 S02E06.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	if got := files(t, filepath.Join(h.sess.cfg.ShowsDir, "Friends", "Season 02")); got != "S02E02.en.srt=srt S01E02 S02E02.mp4=enc S01E02" {
		t.Errorf("encoded: %s", got)
	}
	es, _ := h.store.EncodesForSource(ctx, filepath.Join(newRips, "Friends - S02E02.mkv"))
	if len(es) != 1 || es[0].Title != "Friends - S02E02" || es[0].DestName != filepath.Join("Friends", "Season 02", "Friends - S02E02") ||
		es[0].OutputPath != filepath.Join(h.sess.cfg.ShowsDir, "Friends", "Season 02", "Friends - S02E02.mp4") {
		t.Errorf("queue entry: %+v", es)
	}
	if _, ok, _ := h.store.FindBoxSet(ctx, "Friends", 1); ok {
		t.Error("season 1 still has a box set")
	}
	if _, ok, _ := h.store.FindBoxSet(ctx, "Friends", 2); !ok {
		t.Error("no season 2 box set")
	}
	if prev, _, _ := h.store.LastSuccess(ctx, h.discID("S1 D1")); prev.OutputPath != newRips {
		t.Errorf("disc 1's rip folder = %s", prev.OutputPath)
	}
	// Fixing a disc afterwards finds its files under the new name.
	out, err = h.fixWithoutDisc("\n3,2,1\ny\n", "Friends", "2", "1")
	if err != nil || !strings.Contains(out, "S02E01 renamed S02E03") {
		t.Errorf("fix after rename: %v\n%s", err, out)
	}
}

// A new show name moves the show's folders; its foreign-language answer
// goes with it.
func TestBoxSetRenameShow(t *testing.T) {
	h := newFixHarness(t)
	h.queueing()
	ctx := context.Background()
	h.store.SetShowAllTracks(ctx, "Friends", true)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	out, err := h.fixWithoutDisc("2\nBuddies\n\ny\n", "Friends", "1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(h.sess.cfg.OutputDir, "Friends")); !os.IsNotExist(err) {
		t.Error("old show folder still there")
	}
	if got := files(t, filepath.Join(h.sess.cfg.OutputDir, "Buddies", "Season 01")); got != "Buddies - S01E01.mkv=title1 Buddies - S01E02.mkv=title2 Buddies - S01E03.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	if all, ok, _ := h.store.ShowAllTracks(ctx, "Buddies"); !ok || !all {
		t.Errorf("foreign-language answer: %v %v", all, ok)
	}
}

// Renaming onto a season that has a box set is refused; nothing changes.
func TestBoxSetRenameTaken(t *testing.T) {
	h := newFixHarness(t)
	ctx := context.Background()
	h.mustDisc("FRIENDS_S1_D1", "\n")
	h.mustDisc("FRIENDS_S2_D1", "\n")
	if _, ok, _ := h.store.FindBoxSet(ctx, "Friends", 2); !ok {
		t.Fatal("no season 2 box set")
	}
	before := files(t, h.season())
	out, err := h.fixWithoutDisc("2\nFriends\n2\n", "Friends", "1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "already has a box set") || files(t, h.season()) != before {
		t.Errorf("output:\n%s", out)
	}
}

// In box-set mode the done-disc menu can rename the season, then shows
// the menu again under the new name.
func TestDoneDiscMenuRename(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	out := h.mustDisc("FRIENDS_S1_D1", "4\nFriends\n3\ny\n1\n")
	if strings.Count(out, "was ripped on") != 2 || !strings.Contains(out, "as Friends S03E01–S03E03") {
		t.Errorf("output:\n%s", out)
	}
	if got := files(t, filepath.Join(h.sess.cfg.OutputDir, "Friends", "Season 03")); !strings.Contains(got, "S03E03.mkv=title3") {
		t.Errorf("rips: %s", got)
	}
}

// A season started at the wrong episode (S01E20 instead of S01E01) is
// fixed by changing its first disc's first episode: every later disc
// moves with it. b goes back to the start of the menus.
func TestBoxSetFixFirstEpisode(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "2\n\n\n20\n\n") // Change: first episode 20
	h.mustDisc("FRIENDS_S1_D2", "\n")            // S01E23–S01E25
	if got := files(t, h.season()); !strings.HasPrefix(got, "S01E20.mkv") {
		t.Fatalf("rips: %s", got)
	}
	// A disc; disc 1; b at the first episode: back to the start; then a
	// disc; disc 1; first episode 1; same titles; go ahead.
	out, err := h.fixWithoutDisc("1\n1\nb\n1\n1\n1\n\ny\n", "Friends", "1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := strings.Count(out, "What needs fixing"); n != 2 {
		t.Errorf("menu shown %d times:\n%s", n, out)
	}
	for _, want := range []string{"First episode on this disc", "S01E01  title 1", "rename (was S01E20)",
		"Later discs: S01E23–S01E25 become S01E04–S01E06"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	want := "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title3 S01E04.mkv=title1 S01E05.mkv=title2 S01E06.mkv=title3"
	if got := files(t, h.season()); got != want {
		t.Errorf("rips: %s\nwant %s", got, want)
	}
	if b, _, _ := h.store.FindBoxSet(context.Background(), "Friends", 1); b.NextEpisode != 7 {
		t.Errorf("next episode = %d", b.NextEpisode)
	}
	if got := episodesOf(t, h.store, h.discID("S1 D2")); got != "1:4 2:5 3:6" {
		t.Errorf("disc 2 numbering: %s", got)
	}

	// b (or Cancel) at the first menu changes nothing.
	for _, answers := range []string{"b\n", "4\n"} {
		out, err := h.fixWithoutDisc(answers, "Friends", "1")
		if err != nil || !strings.Contains(out, "Nothing was changed.") {
			t.Errorf("%q: %v\n%s", answers, err, out)
		}
	}
}

// With the disc in the drive, b goes back to the "What now?" menu.
func TestDoneDiscBack(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	before := files(t, h.season())
	out := h.mustDisc("FRIENDS_S1_D1", "3\nb\n\n") // Fix it; b; Skip it
	if n := strings.Count(out, "What now?"); n != 2 || !strings.Contains(out, "skipped at your request") {
		t.Errorf("output:\n%s", out)
	}
	if got := files(t, h.season()); got != before {
		t.Errorf("files changed: %s", got)
	}
}

// Discs whose labels say nothing useful carry on from the database: the
// box set ripped last, or the one this run is ripping. Typing another
// show's name suggests where that show got to.
func TestBoxSetCarriesOnFromDatabase(t *testing.T) {
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n") // Friends S01E01–S01E03
	h.mustDisc("FRIENDS_S2_D1", "\n") // Friends S02E01–S02E03, ripped last

	// blurip started again: the label doesn't say the show, so it carries
	// on the box set ripped last.
	h.sess.boxSet = &boxSetState{}
	out := h.mustDisc("DVD_VIDEO", "\n\n")
	for _, want := range []string{"carrying on Friends season 2, the box set ripped last", "Yes, rip as Friends S02E04–S02E06"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	// Another show, typed in: season 1 from episode 1.
	out = h.mustDisc("P9053DVD", "\n2\nSpaced\n1\n\n\n")
	if !strings.Contains(out, "First episode number on this disc (1-999) [1]") {
		t.Errorf("new show:\n%s", out)
	}
	// The next disc carries on Spaced (the disc before); typing Friends
	// suggests its last season and next episode.
	out = h.mustDisc("BBCDVD1234", "\n2\nfriends\n\n\n\n")
	for _, want := range []string{"Yes, rip as Spaced S01E04–S01E06", "Season (0-99) [2]", "First episode number on this disc (1-999) [7]"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if b, _, _ := h.store.FindBoxSet(context.Background(), "Friends", 2); b.NextEpisode != 10 {
		t.Errorf("Friends season 2 next episode = %d", b.NextEpisode)
	}
}

// A disc that isn't part of the box set (a film put in by mistake) is
// taken out: its episodes are deleted, the later discs move down.
func TestBoxSetFixRemoveDisc(t *testing.T) {
	ctx := context.Background()
	h := newFixHarness(t)
	h.queueing()
	h.mustDisc("FRIENDS_S1_D1", "\n") // S01E01–S01E03
	h.mustDisc("FRIENDS_S1_D2", "\n") // S01E04–S01E06: the film
	h.mustDisc("FRIENDS_S1_D3", "\n") // S01E07–S01E09
	h.encoded("S01E05")
	h.encoded("S01E08")
	film := h.discID("S1 D2")

	out, err := h.fixWithoutDisc("3\n2\ny\n", "Friends", "1") // remove; disc 2; go ahead
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"Removing the disc from the box set:", "delete  title 1", "(was S01E04)",
		"Later discs: S01E07–S01E09 become S01E04–S01E06", "Remove this disc from Friends season 1?", "removed from the box set"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if got := files(t, h.season()); got != "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title3 S01E04.mkv=title1 S01E05.mkv=title2 S01E06.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	if got := files(t, h.shows()); got != "S01E05.en.srt=srt S01E08 S01E05.mp4=enc S01E08" {
		t.Errorf("encodes: %s", got)
	}
	if _, ok, _ := h.store.EpisodesForDisc(ctx, film); ok {
		t.Error("the film is still in the box set")
	}
	if got := episodesOf(t, h.store, h.discID("S1 D3")); got != "1:4 2:5 3:6" {
		t.Errorf("disc 3 numbering: %s", got)
	}
	b, _, _ := h.store.FindBoxSet(ctx, "Friends", 1)
	if b.NextEpisode != 7 || b.LastDisc != 3 {
		t.Errorf("box set = %+v", b)
	}
	es, _ := h.store.Encodes(ctx)
	for _, e := range es {
		if e.Status == store.EncodeWaiting && strings.Contains(e.SourcePath, "S01E0") {
			if _, err := os.Stat(e.SourcePath); err != nil {
				t.Errorf("queue entry for a missing rip: %+v", e)
			}
		}
	}
}

// Removing the last disc, from the menu when it's put in again: the
// season carries on after the disc before.
func TestDoneDiscRemoveLast(t *testing.T) {
	ctx := context.Background()
	h := newFixHarness(t)
	h.mustDisc("FRIENDS_S1_D1", "\n")
	h.mustDisc("FRIENDS_S1_D2", "\n")
	ejects := h.drive.ejects
	out := h.mustDisc("FRIENDS_S1_D2", "5\ny\n") // remove it; go ahead
	if !strings.Contains(out, "Remove it from the box set") || h.drive.ejects != ejects+1 {
		t.Errorf("output:\n%s", out)
	}
	b, _, _ := h.store.FindBoxSet(ctx, "Friends", 1)
	if b.NextEpisode != 4 || b.LastDisc != 1 {
		t.Errorf("box set = %+v", b)
	}
	if got := files(t, h.season()); got != "S01E01.mkv=title1 S01E02.mkv=title2 S01E03.mkv=title3" {
		t.Errorf("rips: %s", got)
	}
	// Put back in, it's a new disc again: not "already ripped".
	out = h.mustDisc("FRIENDS_S1_D2", "\n")
	if strings.Contains(out, "already ripped") || !strings.Contains(out, "Friends S01E04–S01E06") {
		t.Errorf("the removed disc put back in:\n%s", out)
	}
}
