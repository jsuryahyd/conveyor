// Package statusblock parses the <conveyor> block an agent ends its run with (tech-spec §9).
package statusblock

import (
	"fmt"
	"regexp"
	"strings"
)

// Criterion is one acceptance-criteria checklist line.
type Criterion struct {
	Met  bool
	Text string
}

// Block is a parsed status block.
type Block struct {
	Status               string // "done" | "failed"
	Summary, State, Next string
	Criteria             []Criterion
	Learnings, Spawn     []string
	// Decisions are "what — why" lines; Disputes are "D<n> | reason"; Undisputes are "D<n>".
	Decisions, Disputes, Undisputes []string
	// Findings are "fact (source: review|CI|test|human)" lines: what came to light that nobody planned for.
	Findings []string
}

var (
	tagRe  = regexp.MustCompile(`(?i)</?conveyor>`)
	keyRe  = regexp.MustCompile(`^\s*([A-Za-z][A-Za-z_-]*)\s*:\s*(.*)$`)
	critRe = regexp.MustCompile(`^\s*[-*]\s*\[([ xX])\]\s*(.*)$`)
)

// Parse returns the last valid block and the message with that block removed (trimmed).
// ok=false when there is no valid block (missing, or bad status); rest is then msg unchanged.
//
// A "<conveyor>" can also appear as a plain mention, in prose before the block or inside its summary.
// So each </conveyor> is paired with the NEAREST preceding <conveyor> whose body is a valid block;
// opens that fail are skipped and stay in rest. A stray close with no valid open is ignored.
func Parse(msg string) (b Block, rest string, ok bool) {
	var opens [][]int // open tags seen since the last close that produced a block
	var found struct {
		blk        Block
		start, end int
	}
	for _, t := range tagRe.FindAllStringIndex(msg, -1) {
		if msg[t[0]+1] != '/' {
			opens = append(opens, t)
			continue
		}
		for i := len(opens) - 1; i >= 0; i-- {
			if blk, valid := parseBody(msg[opens[i][1]:t[0]]); valid {
				found.blk, found.start, found.end, ok = blk, opens[i][0], t[1], true
				opens = nil
				break
			}
		}
	}
	if !ok {
		return Block{}, msg, false
	}
	return found.blk, strings.TrimSpace(msg[:found.start] + msg[found.end:]), true
}

// emptyLearning reports whether v is a placeholder ("none", "n/a", "-") rather than a real learning.
func emptyLearning(v string) bool {
	switch strings.ToLower(strings.Trim(v, " \t.,;:!-–—*_`'\"()")) {
	case "", "none", "n/a":
		return true
	}
	return false
}

func parseBody(body string) (Block, bool) {
	var b Block
	var key string
	text := map[string][]string{}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := keyRe.FindStringSubmatch(line); m != nil {
			key = strings.ToLower(m[1])
			v := strings.TrimSpace(m[2])
			switch key {
			case "learning":
				if !emptyLearning(v) {
					b.Learnings = append(b.Learnings, v)
				}
			case "decision", "finding", "dispute", "undispute":
				if !emptyLearning(v) {
					p := map[string]*[]string{"decision": &b.Decisions, "finding": &b.Findings, "dispute": &b.Disputes, "undispute": &b.Undisputes}[key]
					*p = append(*p, v)
				}
			case "spawn":
				if !emptySpawn(v) {
					b.Spawn = append(b.Spawn, v)
				}
			default:
				text[key] = append(text[key], v)
			}
			continue
		}
		switch key {
		case "criteria":
			if m := critRe.FindStringSubmatch(line); m != nil {
				b.Criteria = append(b.Criteria, Criterion{Met: m[1] != " ", Text: strings.TrimSpace(m[2])})
			}
		case "summary", "state", "next":
			text[key] = append(text[key], strings.TrimSpace(line))
		}
	}
	join := func(k string) string { return strings.TrimSpace(strings.Join(text[k], "\n")) }
	b.Status = strings.ToLower(join("status"))
	if b.Status != "done" && b.Status != "failed" {
		return Block{}, false
	}
	b.Summary, b.State, b.Next = join("summary"), join("state"), join("next")
	return b, true
}

// emptySpawn reports a spawn line with no title or a placeholder title ("none"), which agents write when they have nothing to spawn.
func emptySpawn(v string) bool {
	title, _, _ := strings.Cut(v, "|")
	title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(title), "[todo]"))
	return title == "" || strings.EqualFold(title, "none")
}

// lists names the repeatable lines of b, so held-block code can treat them alike.
func (b *Block) lists() map[string]*[]string {
	return map[string]*[]string{"learning": &b.Learnings, "decision": &b.Decisions, "finding": &b.Findings,
		"dispute": &b.Disputes, "undispute": &b.Undisputes, "spawn": &b.Spawn}
}

var listKeys = []string{"learning", "decision", "finding", "dispute", "undispute", "spawn"}
var heldRe = regexp.MustCompile(`(?s)\s*<held>(.*?)</held>`)

// Held renders b's repeatable lines as a "<held>" tail, for a reply whose status block is dropped because
// the Stop was blocked. "" when there are none. ExtractHeld reads it back.
func (b Block) Held() string {
	var sb strings.Builder
	for _, k := range listKeys {
		for _, v := range *b.lists()[k] {
			fmt.Fprintf(&sb, "%s: %s\n", k, strings.Join(strings.Fields(v), " "))
		}
	}
	if sb.Len() == 0 {
		return ""
	}
	return "<held>\n" + sb.String() + "</held>"
}

// ExtractHeld strips every "<held>" tail from msg and returns their lines in one Block.
func ExtractHeld(msg string) (held Block, rest string) {
	for _, m := range heldRe.FindAllStringSubmatch(msg, -1) {
		h, _ := parseBody("status: done\n" + m[1])
		held.Merge(h)
	}
	return held, strings.TrimSpace(heldRe.ReplaceAllString(msg, ""))
}

// Merge appends o's repeatable lines to b, skipping any b already has.
func (b *Block) Merge(o Block) {
	for k, src := range o.lists() {
		dst := b.lists()[k]
	next:
		for _, v := range *src {
			for _, have := range *dst {
				if have == v {
					continue next
				}
			}
			*dst = append(*dst, v)
		}
	}
}
