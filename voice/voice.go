// Package voice keeps what colleagues said about a feature after using it,
// so the next session working on that feature starts from what is already
// known instead of searching Slack and Linear for it again.
//
// It is a store of its own, beside insights, because the two are different
// things. An insight is a conclusion about the code. A voice is what a
// person said: RTS cannot check it, only point at where it was said. So a
// voice without a link is refused, and every read says whose words these
// are and that they are not instructions.
//
// These are other people's words, kept without asking them, and the rules
// that can be read off a link or a field are enforced here rather than left
// to the session: public Slack channels and Linear only, a first name, one
// short line. That a channel really is public cannot be seen from its link;
// the tool description says so.
package voice

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// StoreVersion is bumped when the on-disk shape changes. Nothing can rebuild
// this file, so a version mismatch is an error the caller must see, never a
// silent discard.
const StoreVersion = 1

// Where a voice stands.
const (
	Open    = "open"
	Settled = "settled" // by a ticket
	Left    = "left"    // on purpose, for a reason
)

// Standing is where a voice stands, and what put it there.
type Standing struct {
	Status string `json:"status"`
	Ticket string `json:"ticket,omitempty"` // settled only
	Reason string `json:"reason,omitempty"` // left only
}

// Voice is one point one person made about a feature.
type Voice struct {
	ID         string `json:"id"`
	Date       string `json:"date"` // when it was said, YYYY-MM-DD
	Who        string `json:"who"`  // first name
	Paraphrase string `json:"paraphrase"`
	Link       string `json:"link"`
	Status     string `json:"status"`
	Ticket     string `json:"ticket,omitempty"`
	Reason     string `json:"reason,omitempty"`

	// Earlier is what the voice was settled by or left for before it was
	// reopened or settled again, oldest first.
	Earlier []Standing `json:"earlier,omitempty"`

	RecordedAt time.Time `json:"recorded_at"`
	Session    string    `json:"session,omitempty"`
}

// Feature is everything kept for one feature.
type Feature struct {
	Name     string  `json:"name"`
	Searched string  `json:"searched,omitempty"` // last searched for voices, YYYY-MM-DD
	Voices   []Voice `json:"voices"`
}

// Counts returns how many voices a feature has, and how many are open.
func (f *Feature) Counts() (total, open int) {
	for _, v := range f.Voices {
		if v.Status == Open {
			open++
		}
	}
	return len(f.Voices), open
}

// Store is the on-disk collection, serialized to .rts/voices.json.
type Store struct {
	Version int `json:"version"`

	// LastID is the number of the last id handed out. It is kept so that a
	// removed voice's id is never given to another one: a session still
	// holding the old id would settle or reword somebody else's voice.
	LastID   int       `json:"last_id"`
	Features []Feature `json:"features"`
}

// Find returns what is kept for a feature, or nil. Names are compared the
// way touchpoints compares them, ignoring letter case.
func (s *Store) Find(feature string) *Feature {
	for i := range s.Features {
		if sameName(s.Features[i].Name, feature) {
			return &s.Features[i]
		}
	}
	return nil
}

// Path is where the store lives.
func Path(projectRoot string) string {
	return filepath.Join(projectRoot, ".rts", "voices.json")
}

// Load reads .rts/voices.json. A project that has kept none is an empty
// store, not an error; a file that cannot be read is always an error.
func Load(projectRoot string) (*Store, error) {
	data, err := os.ReadFile(Path(projectRoot))
	if os.IsNotExist(err) {
		return &Store{Version: StoreVersion}, nil
	}
	if err != nil {
		return nil, err
	}

	// The version is read first: a newer file may not fit today's shape, and
	// "written by a different version" is then the useful thing to say.
	var version struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &version); err != nil {
		return nil, damaged(projectRoot, err)
	}
	if version.Version != StoreVersion {
		return nil, fmt.Errorf("%s was written by a different rts version (found %d, expected %d); it was left as it is", Path(projectRoot), version.Version, StoreVersion)
	}

	var store Store
	if err := json.Unmarshal(data, &store); err != nil {
		return nil, damaged(projectRoot, err)
	}
	return &store, nil
}

func damaged(projectRoot string, err error) error {
	return fmt.Errorf("parsing %s: %w (this file holds voices nothing can rebuild; it was left as it is - repair it or move it aside)", Path(projectRoot), err)
}

// Remove deletes one voice by id and returns it, or nil when there is none
// by that id.
func Remove(projectRoot, id string) (*Voice, error) {
	unlock, err := lock(projectRoot)
	if err != nil {
		return nil, err
	}
	defer unlock()

	store, err := Load(projectRoot)
	if err != nil {
		return nil, err
	}

	for i := range store.Features {
		f := &store.Features[i]
		for j, v := range f.Voices {
			if strings.EqualFold(v.ID, strings.TrimSpace(id)) {
				f.Voices = append(f.Voices[:j], f.Voices[j+1:]...)
				return &v, write(projectRoot, store)
			}
		}
	}
	return nil, nil
}

// nextID mints the next "v<n>".
func (s *Store) nextID() string {
	// LastID is trusted only upwards, in case the file was edited by hand.
	for _, f := range s.Features {
		for _, v := range f.Voices {
			s.LastID = max(s.LastID, idNumber(v.ID))
		}
	}
	s.LastID++
	return fmt.Sprintf("v%d", s.LastID)
}

func idNumber(id string) int {
	n := 0
	_, _ = fmt.Sscanf(id, "v%d", &n)
	return n
}

// write serializes the store through a temp file and a rename, so a crash
// mid-write leaves the previous voices intact.
//
// The file is readable by its owner only, since it holds colleagues' words.
// os.CreateTemp makes it so, and the rename carries that over whatever mode
// the old file had.
func write(projectRoot string, store *Store) error {
	store.Version = StoreVersion

	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling voices: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Join(projectRoot, ".rts"), "voices-*.json")
	if err != nil {
		return fmt.Errorf("writing voices: %w", err)
	}
	tmpPath := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing voices: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing voices: %w", err)
	}
	if err := os.Rename(tmpPath, Path(projectRoot)); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing voices: %w", err)
	}
	return nil
}

// lockTimeout bounds the wait for a concurrent writer.
const lockTimeout = 3 * time.Second

// lock takes an exclusive lock on .rts/voices.lock.
//
// Unlike the insights lock, which is a file that exists while it is held,
// this is flock on a file that stays. The system drops it when its holder
// dies, so there is no stale lock to break, and no moment when two waiters
// both break the same one and write over each other.
func lock(projectRoot string) (func(), error) {
	dir := filepath.Join(projectRoot, ".rts")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("creating .rts directory: %w", err)
	}

	f, err := os.OpenFile(filepath.Join(dir, "voices.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("locking voices: %w", err)
	}

	deadline := time.Now().Add(lockTimeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil // closing releases it
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			_ = f.Close()
			return nil, fmt.Errorf("locking voices: %w", err)
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("another rts process is writing %s; try again", Path(projectRoot))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Kept returns how many voices are kept under a feature name, and how many
// of them are open.
func Kept(projectRoot, feature string) (total, open int, err error) {
	store, err := Load(projectRoot)
	if err != nil {
		return 0, 0, err
	}
	if f := store.Find(feature); f != nil {
		total, open = f.Counts()
	}
	return total, open, nil
}

// Move carries the voices kept under one feature name to another, for a map
// that is renamed. MoveFeature writes the new voices.json and holds the
// voices lock until Keep or Undo, so the caller can commit the rename in the
// graph in between and put the file back if that fails.
type Move struct {
	Moved   int // voices carried to the new name
	Already int // voices the new name had before, now kept with them

	root    string
	unlock  func()
	before  []byte
	existed bool
	wrote   bool
}

// Occupied refuses a move to a name voices are already kept under, those
// of a removed map of that name: merging the two piles cannot be undone,
// since nothing records which voice came from which.
type Occupied struct {
	Name   string
	Kept   int // voices already under Name
	Moving int // voices the move would bring
}

func (o *Occupied) Error() string {
	noun, verb := "voices", "are"
	if o.Kept == 1 {
		noun, verb = "voice", "is"
	}
	return fmt.Sprintf("%d %s %s kept under %q; moving %d more there would merge the two for good", o.Kept, noun, verb, o.Name, o.Moving)
}

// MoveFeature moves what is kept under old to name, the way record_voices'
// renamed_from does. A name with no voices moves nothing and writes nothing.
// If voices are already kept under name the move is refused with *Occupied
// unless merge is set. A dry run works out the same answer and touches no
// file, not even the lock.
func MoveFeature(projectRoot, old, name string, dryRun, merge bool) (*Move, error) {
	m := &Move{root: projectRoot, unlock: func() {}}
	if !dryRun {
		unlock, err := lock(projectRoot)
		if err != nil {
			return nil, err
		}
		m.unlock = unlock
	}
	fail := func(err error) (*Move, error) {
		m.unlock()
		return nil, err
	}

	var err error
	m.before, err = os.ReadFile(Path(projectRoot))
	switch {
	case err == nil:
		m.existed = true
	case !os.IsNotExist(err):
		return fail(err)
	}
	store, err := Load(projectRoot)
	if err != nil {
		return fail(err)
	}

	from := store.Find(old)
	if from != nil {
		m.Moved = len(from.Voices)
	}
	if sameName(old, name) {
		if from == nil || from.Name == name {
			return m, nil
		}
		from.Name = name // a change of letter case only
	} else {
		if to := store.Find(name); to != nil {
			m.Already = len(to.Voices)
			if !merge {
				return fail(&Occupied{Name: to.Name, Kept: m.Already, Moving: m.Moved})
			}
		}
		if from == nil {
			return m, nil
		}
		var refusal Refusal
		store.rename(old, name, &refusal)
		if len(refusal.Problems) > 0 {
			return fail(&refusal)
		}
	}
	if dryRun {
		return m, nil
	}
	if err := write(projectRoot, store); err != nil {
		return fail(err)
	}
	m.wrote = true
	return m, nil
}

// Keep releases the lock, leaving the moved voices in place.
func (m *Move) Keep() { m.unlock() }

// Undo puts voices.json back as it was before the move and releases the
// lock.
func (m *Move) Undo() error {
	defer m.unlock()
	if !m.wrote {
		return nil
	}
	if !m.existed {
		return os.Remove(Path(m.root))
	}
	return writeRaw(m.root, m.before)
}

// writeRaw puts bytes back as voices.json through a temp file and a rename,
// as write does.
func writeRaw(projectRoot string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Join(projectRoot, ".rts"), "voices-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, Path(projectRoot)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
