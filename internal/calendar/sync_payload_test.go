package calendar

import "testing"

func TestDiffUsesActiveViewTransitions(t *testing.T) {
	tests := []struct {
		name string
		old  Event
		new  Event
		want DiffType
	}{
		{name: "active cancellation is deleted", old: Event{ID: "1", Status: "confirmed"}, new: Event{ID: "1", Status: "cancelled"}, want: DiffDeleted},
		{name: "cancelled reappearance is added", old: Event{ID: "1", Status: "cancelled"}, new: Event{ID: "1", Status: "confirmed"}, want: DiffAdded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Diff([]Event{tt.old}, []Event{tt.new}, 1)
			if len(got) != 1 || got[0].Type != tt.want {
				t.Fatalf("Diff() = %#v, want one diff of type %v", got, tt.want)
			}
		})
	}

	t.Run("repeated cancellation has no visible change", func(t *testing.T) {
		got := Diff(
			[]Event{{ID: "1", Status: "cancelled"}},
			[]Event{{ID: "1", Status: "cancelled"}},
			1,
		)
		if len(got) != 0 {
			t.Fatalf("Diff() = %#v, want no diffs", got)
		}
	})
}

func TestCountDiffs(t *testing.T) {
	got := CountDiffs([]DiffResult{{Type: DiffAdded}, {Type: DiffModified}, {Type: DiffDeleted}, {Type: DiffDeleted}})
	want := (SyncCounts{Added: 1, Modified: 1, Deleted: 2})
	if got != want {
		t.Fatalf("CountDiffs() = %#v, want %#v", got, want)
	}
}
