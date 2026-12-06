package statusblock

import "testing"

const full = `Did the work.

<conveyor>
status: done
summary: Implemented it.
 More detail.
state: branch cv/CV-1-x, PR #4, tests: pass
Next: nothing
criteria:
- [x] AC1 — shown
- [ ] AC2 — why not
learning: first lesson
LEARNING: second lesson
spawn: child one
bogus: ignored
</conveyor>
trailing`

func TestFull(t *testing.T) {
	b, rest, ok := Parse(full)
	if !ok || b.Status != "done" {
		t.Fatalf("ok=%v b=%+v", ok, b)
	}
	if b.Summary != "Implemented it.\nMore detail." || b.State != "branch cv/CV-1-x, PR #4, tests: pass" || b.Next != "nothing" {
		t.Fatalf("%+v", b)
	}
	if len(b.Criteria) != 2 || !b.Criteria[0].Met || b.Criteria[1].Met || b.Criteria[1].Text != "AC2 — why not" {
		t.Fatalf("criteria %+v", b.Criteria)
	}
	if len(b.Learnings) != 2 || b.Learnings[1] != "second lesson" || len(b.Spawn) != 1 {
		t.Fatalf("%+v", b)
	}
	if rest != "Did the work.\n\n\ntrailing" {
		t.Fatalf("rest %q", rest)
	}
}

func TestNoBlockAndInvalid(t *testing.T) {
	for _, m := range []string{"plain", "<conveyor>\nsummary: x\n</conveyor>", "<conveyor>\nstatus: maybe\n</conveyor>"} {
		if _, rest, ok := Parse(m); ok || rest != m {
			t.Fatalf("%q ok=%v rest=%q", m, ok, rest)
		}
	}
}

func TestLastWins(t *testing.T) {
	b, rest, ok := Parse("<conveyor>\nstatus: failed\n</conveyor>\nmid\n<conveyor>\nstatus: DONE\n</conveyor>")
	if !ok || b.Status != "done" {
		t.Fatalf("%+v", b)
	}
	if rest != "<conveyor>\nstatus: failed\n</conveyor>\nmid" {
		t.Fatalf("rest %q", rest)
	}
}

func TestLearningNoneIgnored(t *testing.T) {
	for _, v := range []string{"none", "None", " NONE. ", "n/a", "N/A.", "-", "—", "`none`"} {
		if b, _, _ := Parse("<conveyor>\nstatus: done\nlearning: " + v + "\n</conveyor>"); len(b.Learnings) != 0 {
			t.Fatalf("%q kept: %+v", v, b.Learnings)
		}
	}
}

func TestSpawnPlaceholderSkipped(t *testing.T) {
	b, _, ok := Parse("<conveyor>\nstatus: done\nspawn: none | nothing\nspawn: None\nspawn: [todo] NONE | x\nspawn: | x\nspawn: real | do it\n</conveyor>")
	if !ok || len(b.Spawn) != 1 || b.Spawn[0] != "real | do it" {
		t.Fatalf("%v %+v", ok, b.Spawn)
	}
}

func TestDecisionLines(t *testing.T) {
	b, _, ok := Parse("<conveyor>\nstatus: done\ndecision: use X — it is simple\ndecision: none\ndecision: use Y — why\ndispute: D3 | it breaks Z\nundispute: D4\n</conveyor>")
	if !ok || len(b.Decisions) != 2 || b.Decisions[0] != "use X — it is simple" || len(b.Disputes) != 1 || b.Disputes[0] != "D3 | it breaks Z" || len(b.Undisputes) != 1 || b.Undisputes[0] != "D4" {
		t.Fatalf("%v %+v", ok, b)
	}
}

const realBlock = "<conveyor>\nstatus: done\nsummary: ok\n</conveyor>"

// CV-257: a tag mentioned in prose must not open a block that swallows the real one.
func TestTagMentionedInProse(t *testing.T) {
	for _, tc := range []struct{ name, msg, rest string }{
		{"backticked open before block", "A run that finishes without a `<conveyor>` block fails.\n" + realBlock, "A run that finishes without a `<conveyor>` block fails."},
		{"several open mentions", "`<conveyor>` and <conveyor> and `<conveyor>`\n" + realBlock, "`<conveyor>` and <conveyor> and `<conveyor>`"},
		{"mention on the line before the block tag", "see <conveyor>\n" + realBlock, "see <conveyor>"},
		{"stray close before block", "oops </conveyor> then\n" + realBlock, "oops </conveyor> then"},
		{"mention after block", realBlock + "\nlater `<conveyor>` again", "later `<conveyor>` again"},
		{"stray close after block", realBlock + "\n</conveyor>", "</conveyor>"},
		{"mixed case mentions", "<CONVEYOR> x\n" + realBlock, "<CONVEYOR> x"},
		{"mention with prose and text on both sides", "a <conveyor> b\n" + realBlock + "\nc </conveyor> d", "a <conveyor> b\n\nc </conveyor> d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, rest, ok := Parse(tc.msg)
			if !ok || b.Status != "done" || b.Summary != "ok" {
				t.Fatalf("ok=%v b=%+v", ok, b)
			}
			if rest != tc.rest {
				t.Fatalf("rest %q want %q", rest, tc.rest)
			}
		})
	}
}

func TestUnpairedTagsAreNoBlock(t *testing.T) {
	for _, m := range []string{
		"",
		"<conveyor>\nstatus: done",                // never closed
		"status: done\n</conveyor>",               // never opened
		"</conveyor>\nstatus: done\n<conveyor>",   // close before open
		"`<conveyor>` ... `</conveyor>`",          // mention pair, empty body
		"<conveyor>\n<conveyor>\nstatus: done\n",  // two opens, no close
		"<conveyor status: done </conveyor>",      // malformed open tag
		"<conveyor >\nstatus: done\n</conveyor>",  // tag with space is not our tag
		"<conveyors>\nstatus: done\n</conveyors>", // different tag name
		"<conveyor>\nstatus: done\n</ conveyor>",  // malformed close
	} {
		if _, rest, ok := Parse(m); ok || rest != m {
			t.Fatalf("%q ok=%v rest=%q", m, ok, rest)
		}
	}
}

// An invalid pair after a valid one must not hide it; an invalid pair before it stays in rest.
func TestInvalidPairsAroundValid(t *testing.T) {
	bad := "<conveyor>\nstatus: maybe\n</conveyor>"
	b, rest, ok := Parse(realBlock + "\n" + bad)
	if !ok || b.Summary != "ok" || rest != bad {
		t.Fatalf("ok=%v b=%+v rest=%q", ok, b, rest)
	}
	b, rest, ok = Parse(bad + "\n" + realBlock)
	if !ok || b.Summary != "ok" || rest != bad {
		t.Fatalf("ok=%v b=%+v rest=%q", ok, b, rest)
	}
}

func TestMentionBetweenTwoBlocks(t *testing.T) {
	first := "<conveyor>\nstatus: failed\n</conveyor>"
	b, rest, ok := Parse(first + "\nsee `<conveyor>` docs\n" + realBlock)
	if !ok || b.Status != "done" || rest != first+"\nsee `<conveyor>` docs" {
		t.Fatalf("ok=%v b=%+v rest=%q", ok, b, rest)
	}
}

func TestTagCaseAndWhitespace(t *testing.T) {
	b, rest, ok := Parse("hi\r\n<Conveyor>\r\nStatus:   Failed  \r\nsummary: s\r\n</CONVEYOR>\r\nbye")
	if !ok || b.Status != "failed" || b.Summary != "s" {
		t.Fatalf("ok=%v b=%+v", ok, b)
	}
	if rest != "hi\r\n\r\nbye" {
		t.Fatalf("rest %q", rest)
	}
}

func TestBlockOnOneLine(t *testing.T) {
	b, rest, ok := Parse("x <conveyor>status: done</conveyor> y")
	if !ok || b.Status != "done" || rest != "x  y" {
		t.Fatalf("ok=%v b=%+v rest=%q", ok, b, rest)
	}
}

func TestStatusRequired(t *testing.T) {
	for _, body := range []string{"", "summary: x", "status:", "status: ok", "status: done.", "state: done"} {
		if _, ok := parseBody(body); ok {
			t.Fatalf("%q accepted", body)
		}
	}
	for _, body := range []string{"status: done", "STATUS: FAILED", "  status  :  done  "} {
		if _, ok := parseBody(body); !ok {
			t.Fatalf("%q rejected", body)
		}
	}
}

func TestCriteriaForms(t *testing.T) {
	b, _, _ := Parse("<conveyor>\nstatus: done\ncriteria:\n- [x] a\n* [X] b\n  - [ ] c\n- [] bad\n- plain\nnot a criterion\nnext: n\n- [x] after next\n</conveyor>")
	want := []Criterion{{true, "a"}, {true, "b"}, {false, "c"}}
	if len(b.Criteria) != len(want) {
		t.Fatalf("%+v", b.Criteria)
	}
	for i, w := range want {
		if b.Criteria[i] != w {
			t.Fatalf("%d: %+v want %+v", i, b.Criteria[i], w)
		}
	}
	if b.Next != "n\n- [x] after next" { // lines after next: belong to next, not criteria
		t.Fatalf("next %q", b.Next)
	}
}

func TestMultilineFieldsAndOrder(t *testing.T) {
	b, _, _ := Parse("<conveyor>\nsummary: line1\n  line2\n\nline4\nstate: s1\nstatus: done\nnext: n1\nnext: n2\n</conveyor>")
	if b.Summary != "line1\nline2\n\nline4" || b.State != "s1" || b.Next != "n1\nn2" || b.Status != "done" {
		t.Fatalf("%+v", b)
	}
}

func TestUnknownAndRepeatedKeys(t *testing.T) {
	b, _, _ := Parse("<conveyor>\nstatus: done\nfoo: bar\n- [x] ignored, not under criteria\nfinding: f1 (source: CI)\nFinding: f2\nfinding: none\ndecision: d\n</conveyor>")
	if len(b.Findings) != 2 || b.Findings[1] != "f2" || len(b.Decisions) != 1 || len(b.Criteria) != 0 {
		t.Fatalf("%+v", b)
	}
}

func TestSpawnKeepsFullLine(t *testing.T) {
	b, _, _ := Parse("<conveyor>\nstatus: done\nspawn: [todo] child | desc: with colon | and pipes\n</conveyor>")
	if len(b.Spawn) != 1 || b.Spawn[0] != "[todo] child | desc: with colon | and pipes" {
		t.Fatalf("%+v", b.Spawn)
	}
}

func TestEmptyHelpers(t *testing.T) {
	for v, want := range map[string]bool{"": true, "none": true, "(none)": true, "*n/a*": true, "real": false, "none yet": false} {
		if got := emptyLearning(v); got != want {
			t.Fatalf("emptyLearning(%q)=%v", v, got)
		}
	}
	for v, want := range map[string]bool{"": true, "none": true, "[todo] None | x": true, "| x": true, "[todo] | x": true, "a": false, "[todo] a": false} {
		if got := emptySpawn(v); got != want {
			t.Fatalf("emptySpawn(%q)=%v", v, got)
		}
	}
}

// A mention inside the block's own fields must not invalidate it (agents write about Conveyor itself).
func TestMentionInsideBody(t *testing.T) {
	for _, tc := range []struct{ name, msg, rest, summary string }{
		{"in summary", "<conveyor>\nstatus: done\nsummary: fixed the `<conveyor>` parsing\n</conveyor>", "", "fixed the `<conveyor>` parsing"},
		{"in summary plus prose mention", "see `<conveyor>`\n<conveyor>\nstatus: done\nsummary: a <conveyor> b\n</conveyor>", "see `<conveyor>`", "a <conveyor> b"},
		{"on its own line", "<conveyor>\nstatus: done\nsummary: x\n<conveyor>\n</conveyor>", "", "x\n<conveyor>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, rest, ok := Parse(tc.msg)
			if !ok || b.Summary != tc.summary || rest != tc.rest {
				t.Fatalf("ok=%v summary=%q rest=%q", ok, b.Summary, rest)
			}
		})
	}
	b, _, ok := Parse("<conveyor>\nstatus: done\nnext: use <conveyor> tags\n</conveyor>")
	if !ok || b.Next != "use <conveyor> tags" {
		t.Fatalf("ok=%v next=%q", ok, b.Next)
	}
}
