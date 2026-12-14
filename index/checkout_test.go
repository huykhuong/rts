package index

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckoutIndex_ReusedUntilTheCodeMoves(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "app/models/chart_legend_row.rb", "class ChartLegendRow\nend\n")

	first, err := CheckoutIndex(dir)
	if err != nil {
		t.Fatalf("CheckoutIndex: %v", err)
	}
	if found := Find(first, "ChartLegendRow"); len(found.Symbols) != 1 {
		t.Fatalf("the checkout's class is not in its index: %+v", found)
	}

	// Nothing changed, so the index built a moment ago is handed back as is.
	again, _ := CheckoutIndex(dir)
	if again != first {
		t.Errorf("an unchanged checkout was indexed again")
	}

	// A restamp with identical content is not a change either.
	restamp(t, dir, "app/models/chart_legend_row.rb")
	if again, _ := CheckoutIndex(dir); again != first {
		t.Errorf("a restamped but identical file caused a rebuild")
	}

	writeFile(t, dir, "app/models/meeting_screenshot.rb", "class AddMeetingScreenshot\nend\n")
	fresh, _ := CheckoutIndex(dir)
	if fresh == first || len(Find(fresh, "AddMeetingScreenshot").Symbols) != 1 {
		t.Errorf("a class added to the checkout was not picked up")
	}

	if _, err := os.Stat(filepath.Join(dir, ".rts")); !os.IsNotExist(err) {
		t.Errorf("indexing a checkout in memory created a .rts directory in it")
	}
}

func TestCheckoutIndex_KeepsOnlyTheMostRecentlyUsed(t *testing.T) {
	var dirs []string
	var idxs []*IndexFile
	for i := 0; i <= maxCheckoutIndexes; i++ {
		dir := t.TempDir()
		writeFile(t, dir, "a.rb", "class A\nend\n")
		idx, err := CheckoutIndex(dir)
		if err != nil {
			t.Fatal(err)
		}
		dirs, idxs = append(dirs, dir), append(idxs, idx)
	}

	if again, _ := CheckoutIndex(dirs[len(dirs)-1]); again != idxs[len(idxs)-1] {
		t.Errorf("the most recent checkout's index was not kept")
	}
	if again, _ := CheckoutIndex(dirs[0]); again == idxs[0] {
		t.Errorf("more than %d checkout indexes were kept", maxCheckoutIndexes)
	}
}
