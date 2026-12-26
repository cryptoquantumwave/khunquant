package heartbeat

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// Contract is how a heartbeat turn reports what it found, and so which
// HEARTBEAT.md the model needs.
type Contract int

const (
	// ContractLegacy is the v1 contract: the model calls the `message` tool to
	// reach the user, to whichever chat was last active.
	ContractLegacy Contract = iota
	// ContractGoverned is the v2 contract: the model declares topics with
	// respond_proactive and the runtime decides and delivers to the owner.
	ContractGoverned
)

func (c Contract) String() string {
	if c == ContractGoverned {
		return "governed"
	}
	return "legacy"
}

// V1Marker is a phrase only the v1 template contains ("How delivery actually
// works"): the section that tells the model to call `message`.
const V1Marker = "How delivery actually works"

// V2Marker is the phrase of the marker line the v2 template starts with.
const V2Marker = "khunquant:heartbeat-template v2"

// templateV2 is the v2 HEARTBEAT.md: the only copy of its text, and the file every
// heartbeat mode runs on. It tells the model to report with respond_proactive when
// it has that tool (a governed or sweep heartbeat) and to send one short `message`
// when it does not (a legacy heartbeat). workspace/HEARTBEAT.md, which onboarding
// copies to new installs, is a byte-identical copy (a test holds them together);
// `khunquant heartbeat upgrade-template` moves an existing install to it, and a
// missing file is recreated from it in every mode.
//
//go:embed template_v2.md
var templateV2 string

// TemplateV2 returns the full v2 template, as upgrade-template writes it.
func TemplateV2() string { return templateV2 }

// IsV1Template reports whether content is (or still contains) the v1 template's
// delivery instructions.
func IsV1Template(content string) bool { return strings.Contains(content, V1Marker) }

// IsV2Template reports whether content carries the v2 marker line.
func IsV2Template(content string) bool { return strings.Contains(content, V2Marker) }

// idleTemplateV2 is the v2 template up to and including the line that separates
// instructions from the user's tasks, so that a missing file is recreated as a
// file that runs nothing until the user adds a task - the same as the legacy
// default. It is cut from the embedded template, so the text has one source.
func idleTemplateV2() string {
	i := strings.Index(templateV2, userTasksMarker)
	if i < 0 {
		return templateV2
	}
	return templateV2[:i+len(userTasksMarker)] + "\n"
}

// defaultTasksV2 is what the v2 template lists under its tasks line: the one default
// task, which asks for the full scan the template describes.
func defaultTasksV2() string {
	i := strings.Index(templateV2, userTasksMarker)
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(templateV2[i+len(userTasksMarker):])
}

// normalizeText unifies line endings and trailing blanks and trims, so that a file
// saved by an editor that changed them still compares equal to the template.
func normalizeText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// SweepContent is the part of HEARTBEAT.md a sweep turn is given.
//
// The default v2 template is written for a heartbeat that scans the portfolio by
// hand: its "Step 1" tells the model to call a dozen tools, which a sweep has
// already made unnecessary (the changes and a portfolio summary come in the prompt,
// computed by code) and which cost a model call each. So for the untouched template
// the sweep keeps only what the owner added below the tasks line: the default task
// ("run the full portfolio + market scan above") is dropped with the scan it refers
// to, and whatever the owner wrote there stays, in their words.
//
// A file that is not the untouched template is the owner's: it is returned whole
// (an edited template, a v1 file, a file with no tasks line), and its cost is
// theirs. The file itself is never changed.
func SweepContent(content string) string {
	i := strings.Index(content, userTasksMarker)
	t := strings.Index(templateV2, userTasksMarker)
	if i < 0 || t < 0 || !IsV2Template(content) {
		return content
	}
	if normalizeText(content[:i+len(userTasksMarker)]) != normalizeText(templateV2[:t+len(userTasksMarker)]) {
		return content // the owner edited the template's own text
	}
	tasks := normalizeText(content[i+len(userTasksMarker):])
	if def := normalizeText(defaultTasksV2()); def != "" {
		tasks = normalizeText(strings.Replace(tasks, def, "", 1))
	}
	return tasks
}

// SweepPrompt is the prompt a sweep heartbeat gives its turn in place of
// GovernedPrompt: the time and the owner's own tasks (SweepContent), with no
// instruction to scan, because the sweep's prompt already carries what changed and
// says how to judge it. now is formatted by the caller.
func SweepPrompt(now, content string) string {
	tasks := SweepContent(content)
	if tasks == "" {
		return fmt.Sprintf("# Heartbeat Check\n\nCurrent time: %s\n", now)
	}
	return fmt.Sprintf("# Heartbeat Check\n\nCurrent time: %s\n\n"+
		"The owner's own heartbeat tasks (they apply on top of the rules above):\n\n%s\n", now, tasks)
}

// TemplateAdvisory returns what to tell the operator when content is the v1
// template, and whether it is a warning (true) or only a notice (false); it
// returns "" when there is nothing to say. It never changes the file: a user's
// HEARTBEAT.md is theirs.
//
//   - governed or sweep with a v1 file (a warning): the turn still works, because
//     the proactive contract the runtime puts ahead of the file tells the model to
//     use respond_proactive and `message` is not available; the file's own
//     instructions are wrong for it and cost tokens.
//   - legacy with a v1 file (a notice): it keeps working exactly as before; the v2
//     file is shorter and also works in legacy mode.
//
// A v2 file is right under every contract, so it has no advisory.
func TemplateAdvisory(content string, c Contract) (msg string, warn bool) {
	if !IsV1Template(content) || IsV2Template(content) {
		return "", false
	}
	if c == ContractGoverned {
		return "HEARTBEAT.md is the v1 template: it tells the model to call the `message` tool, " +
			"which a governed heartbeat does not have. The heartbeat still works and its decisions are " +
			"delivered through attention, but the file's instructions are out of date. " +
			"Run `khunquant heartbeat upgrade-template` to back it up as HEARTBEAT.md.v1.bak and switch to v2 " +
			"(your tasks are kept)", true
	}
	return "HEARTBEAT.md is the v1 template. It keeps working as it is, and has not been changed. " +
		"The v2 template is shorter and works in every heartbeat mode: run " +
		"`khunquant heartbeat upgrade-template` to back this file up as HEARTBEAT.md.v1.bak and switch to it " +
		"(your tasks are kept)", false
}

// warnLog and infoLog are the sinks for TemplateAdvisory; tests replace them.
var (
	warnLog = func(msg string, fields map[string]any) { logger.WarnCF("heartbeat", msg, fields) }
	infoLog = func(msg string, fields map[string]any) { logger.InfoCF("heartbeat", msg, fields) }
)

// firstV2Head is the instructions of the v2 template as it was first shipped, by its hash. An
// installation keeps the file it was given, and it is still nobody's own.
const firstV2Head = "0b858017117ee3ea"

// HasOwnTasks reports whether content asks for something that no shipped HEARTBEAT.md does: a
// task the owner added, or a text they changed. Only a model can carry that out.
func HasOwnTasks(content string) bool {
	if !IsV2Template(content) {
		_, outcome := UpgradeToV2(content)
		return outcome == TasksKept || outcome == TasksWholeFile
	}
	if head, tasks, ok := strings.Cut(content, userTasksMarker); ok {
		if sum := sha256.Sum256([]byte(normalizeText(head + userTasksMarker))); hex.EncodeToString(sum[:8]) == firstV2Head {
			return strings.TrimSpace(tasks) != "" && !sameWords(tasks, defaultTasksV2())
		}
	}
	return SweepContent(content) != ""
}
