import type { AgenticMode, ProactiveStatus, Writer } from "@/api/proactive"

export interface AgenticDraft {
  mode: AgenticMode
  custom: Record<string, Writer>
}

export function agenticFromStatus(s: ProactiveStatus): AgenticDraft {
  return {
    mode: s.agentic.mode,
    custom: Object.fromEntries(s.agentic.features.map((f) => [f.feature, f.custom])),
  }
}

export function writerIn(d: AgenticDraft, feature: string): Writer {
  if (d.mode === "custom") return d.custom[feature]
  return d.mode === "low" ? "template" : "agent"
}

// choose sets one row. In Full or Low that starts Custom from what the mode did, for every
// feature and not only the ones shown.
export function choose(d: AgenticDraft, feature: string, writer: Writer): AgenticDraft {
  const custom = Object.fromEntries(
    Object.keys(d.custom).map((f) => [f, writerIn(d, f)]),
  )
  return { mode: "custom", custom: { ...custom, [feature]: writer } }
}
