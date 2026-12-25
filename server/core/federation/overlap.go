// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package federation

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"unicode"
)

// anyDirectory matches every directory as matchTarget returns it.
const anyDirectory = `^([^/]+/)+$`

// compileOwnedDir compiles an owned_dirs expression, and rejects those that
// can't be compared with others or could never match a directory.
func compileOwnedDir(expr string) (*regexp.Regexp, error) {
	pattern, err := regexp.Compile(expr)
	if err != nil {
		return nil, err
	}
	prog, err := compileProg(expr)
	if err != nil {
		return nil, err
	}
	if prog.StartCond()&syntax.EmptyBeginText == 0 {
		return nil, errors.New(`must start with ^; write alternatives as ^(a|b)`)
	}
	for _, inst := range prog.Inst {
		if inst.Op != syntax.InstEmptyWidth {
			continue
		}
		if syntax.EmptyOp(inst.Arg)&^(syntax.EmptyBeginText|syntax.EmptyEndText) != 0 {
			return nil, errors.New(`\b, \B and multi-line mode aren't supported`)
		}
	}
	if _, ok := overlap(expr, anyDirectory); !ok {
		return nil, errors.New(`can't match any directory: paths are relative to the repository root and end with "/"`)
	}
	return pattern, nil
}

func compileProg(expr string) (*syntax.Prog, error) {
	parsed, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return nil, err
	}
	prog, err := syntax.Compile(parsed.Simplify())
	if err != nil {
		return nil, fmt.Errorf("compiling: %w", err)
	}
	return prog, nil
}

// matched is the state of an expression that has already matched. Whatever
// follows doesn't change that.
const matched = -1

// position is how far one expression has got through the text.
type position struct {
	pc int
	// atEnd is set once the expression has required the end of the text.
	atEnd bool
}

// overlap reports whether some text matches both expressions, and gives an
// example. Both must start with ^ and use no empty-width assertions other than
// the start and end of the text, which compileOwnedDir checks.
//
// It walks both compiled programs in step, one rune at a time, and stops when
// both have matched.
func overlap(a, b string) (string, bool) {
	progA, errA := compileProg(a)
	progB, errB := compileProg(b)
	if errA != nil || errB != nil {
		return "", false
	}

	type pair struct{ a, b position }
	type step struct {
		pair pair
		text string
	}
	var queue []step
	seen := make(map[pair]bool)
	add := func(as, bs []position, text string) {
		for _, pa := range as {
			for _, pb := range bs {
				if p := (pair{pa, pb}); !seen[p] {
					seen[p] = true
					queue = append(queue, step{p, text})
				}
			}
		}
	}

	add(follow(progA, progA.Start, true), follow(progB, progB.Start, true), "")
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		pa, pb := current.pair.a, current.pair.b
		if pa.pc == matched && pb.pc == matched {
			return current.text, true
		}
		if pa.atEnd || pb.atEnd {
			// One needs the text to end here, and the other needs more of it.
			continue
		}
		// Any rune both accept leads to the same positions, so one is enough.
		if r, ok := sharedRune(progA, pa, progB, pb); ok {
			add(advance(progA, pa), advance(progB, pb), current.text+string(r))
		}
	}
	return "", false
}

// advance returns the positions after the instruction at p consumes a rune.
func advance(prog *syntax.Prog, p position) []position {
	if p.pc == matched {
		return []position{p}
	}
	return follow(prog, int(prog.Inst[p.pc].Out), false)
}

// follow returns the positions reachable from pc without consuming a rune:
// instructions that consume one, and matched.
func follow(prog *syntax.Prog, pc int, atStart bool) []position {
	var positions []position
	seen := make(map[position]bool)
	var visit func(position)
	visit = func(p position) {
		if seen[p] {
			return
		}
		seen[p] = true
		inst := prog.Inst[p.pc]
		switch inst.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			visit(position{int(inst.Out), p.atEnd})
			visit(position{int(inst.Arg), p.atEnd})
		case syntax.InstCapture, syntax.InstNop:
			visit(position{int(inst.Out), p.atEnd})
		case syntax.InstEmptyWidth:
			op := syntax.EmptyOp(inst.Arg)
			if op&syntax.EmptyBeginText != 0 && !atStart {
				return
			}
			visit(position{int(inst.Out), p.atEnd || op&syntax.EmptyEndText != 0})
		case syntax.InstMatch:
			positions = append(positions, position{matched, p.atEnd})
		case syntax.InstFail:
		default:
			if !p.atEnd {
				positions = append(positions, p)
			}
		}
	}
	visit(position{pc: pc})
	return positions
}

// sharedRune returns a rune that both positions accept. Two sets of ranges
// that intersect always share the low end of a range from one of them, so only
// those need checking, after a few that make examples readable.
func sharedRune(progA *syntax.Prog, a position, progB *syntax.Prog, b position) (rune, bool) {
	candidates := []rune{'a', '1', '/'}
	candidates = append(candidates, rangeStarts(progA, a)...)
	candidates = append(candidates, rangeStarts(progB, b)...)
	for _, r := range candidates {
		if accepts(progA, a, r) && accepts(progB, b, r) {
			return r, true
		}
	}
	return 0, false
}

func accepts(prog *syntax.Prog, p position, r rune) bool {
	if p.pc == matched {
		return true
	}
	return prog.Inst[p.pc].MatchRune(r)
}

func rangeStarts(prog *syntax.Prog, p position) []rune {
	if p.pc == matched {
		return nil
	}
	inst := prog.Inst[p.pc]
	switch inst.Op {
	case syntax.InstRuneAny:
		return []rune{0}
	case syntax.InstRuneAnyNotNL:
		return []rune{0, '\n' + 1}
	}
	if len(inst.Rune) == 1 {
		// A single rune may match its other cases too.
		starts := []rune{inst.Rune[0]}
		for r := unicode.SimpleFold(inst.Rune[0]); r != inst.Rune[0]; r = unicode.SimpleFold(r) {
			starts = append(starts, r)
		}
		return starts
	}
	var starts []rune
	for i := 0; i < len(inst.Rune); i += 2 {
		starts = append(starts, inst.Rune[i])
	}
	return starts
}
