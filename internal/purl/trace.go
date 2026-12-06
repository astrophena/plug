// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package purl

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type traceStep struct {
	method     string
	deps       []int
	suppressed bool
	skipped    bool
	err        error
}

type traceRound struct {
	pipelined bool
	duration  time.Duration
	steps     []traceStep
}

type execTrace struct {
	rounds []traceRound
}

func (t *execTrace) recordRound(r traceRound) { t.rounds = append(t.rounds, r) }

func buildTraceRound(pipelined bool, dur time.Duration, steps []*planStep, outcomes []stepOutcome, roundErr error) traceRound {
	ts := make([]traceStep, len(steps))
	for i, step := range steps {
		s := traceStep{
			method:     step.info.Name,
			deps:       step.deps,
			suppressed: !step.wantResponse,
		}
		if roundErr != nil {
			s.err = roundErr
		} else if i < len(outcomes) {
			s.err = outcomes[i].err
			s.skipped = isDependencyFailedErr(outcomes[i].raw)
		}
		ts[i] = s
	}
	return traceRound{
		pipelined: pipelined,
		duration:  dur,
		steps:     ts,
	}
}

func formatTrace(t *execTrace, color bool) string {
	if t == nil || len(t.rounds) == 0 {
		return ""
	}

	var (
		requests   = len(t.rounds)
		totalCalls int
		pipelined  int
		suppressed int
		netTotal   time.Duration
	)
	for _, r := range t.rounds {
		totalCalls += len(r.steps)
		netTotal += r.duration
		if r.pipelined {
			pipelined += len(r.steps)
		}
		for _, s := range r.steps {
			if s.suppressed {
				suppressed++
			}
		}
	}
	savedRTTs := totalCalls - requests

	paint := func(code, text string) string {
		if !color || code == "" {
			return text
		}
		return "\x1b[" + code + "m" + text + "\x1b[39m"
	}

	var b strings.Builder
	b.WriteString(paint("90", "trace:"))
	b.WriteByte(' ')
	b.WriteString(paint("36", plural(requests, "request", "requests")))
	b.WriteString(paint("90", ", "))
	b.WriteString(paint("36", plural(totalCalls, "call", "calls")))

	var details []string
	if pipelined > 0 {
		details = append(details, paint("32", fmt.Sprintf("%d pipelined", pipelined)))
	}
	if suppressed > 0 {
		details = append(details, paint("90", fmt.Sprintf("%d suppressed", suppressed)))
	}
	if savedRTTs > 0 {
		details = append(details, paint("32", plural(savedRTTs, "RTT", "RTTs")+" saved"))
	}
	if len(details) > 0 {
		b.WriteString(paint("90", " ("))
		for i, d := range details {
			if i > 0 {
				b.WriteString(paint("90", ", "))
			}
			b.WriteString(d)
		}
		b.WriteString(paint("90", ")"))
	}
	b.WriteString(paint("90", ", "))
	b.WriteString(paint("33", formatDuration(netTotal)))
	b.WriteByte('\n')

	for i, r := range t.rounds {
		kind := "request"
		if r.pipelined {
			kind = "pipeline"
		}
		b.WriteString("  ")
		b.WriteString(paint("90", fmt.Sprintf("#%d", i+1)))
		b.WriteByte(' ')
		if r.pipelined {
			b.WriteString(paint("32", kind))
		} else {
			b.WriteString(paint("36", kind))
		}
		b.WriteString(paint("90", " ("))
		if r.pipelined {
			b.WriteString(paint("36", plural(len(r.steps), "call", "calls")))
			b.WriteString(paint("90", ", "))
		}
		b.WriteString(paint("33", formatDuration(r.duration)))
		b.WriteString(paint("90", ")"))

		if !r.pipelined && len(r.steps) == 1 {
			step := r.steps[0]
			b.WriteString(paint("90", ": "))
			b.WriteString(paint("34", clean(step.method)))
			writeTraceStatus(&b, step, paint)
			b.WriteByte('\n')
			continue
		}
		b.WriteByte('\n')
		for j, step := range r.steps {
			b.WriteString("    ")
			b.WriteString(paint("90", fmt.Sprintf("[%d]", j)))
			b.WriteByte(' ')
			b.WriteString(paint("34", clean(step.method)))
			if len(step.deps) > 0 {
				b.WriteByte(' ')
				refs := make([]string, len(step.deps))
				for k, dep := range step.deps {
					refs[k] = "#" + strconv.Itoa(dep)
				}
				b.WriteString(paint("35", "← "+strings.Join(refs, ", ")))
			}
			if step.suppressed {
				b.WriteByte(' ')
				b.WriteString(paint("90", "(suppressed)"))
			}
			writeTraceStatus(&b, step, paint)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func writeTraceStatus(b *strings.Builder, step traceStep, paint func(string, string) string) {
	if step.skipped {
		b.WriteByte(' ')
		b.WriteString(paint("33", "[skipped]"))
	} else if step.err != nil {
		b.WriteByte(' ')
		b.WriteString(paint("31", "[error]"))
	}
}

func plural(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func formatDuration(d time.Duration) string {
	switch {
	case d < time.Microsecond:
		return d.String()
	case d < time.Millisecond:
		return d.Round(time.Microsecond).String()
	case d < time.Second:
		return d.Round(10 * time.Microsecond).String()
	default:
		return d.Round(time.Millisecond).String()
	}
}
