import { useQuery } from "@tanstack/react-query"
import { useTranslation } from "react-i18next"

import type {
  AgenticFeature,
  AgenticMode,
  AgenticSettings,
  ProactiveStatus,
  Writer,
} from "@/api/proactive"
import { type WriterCount, getMetrics } from "@/api/proactive-dashboard"
import {
  type AgenticDraft,
  choose,
  writerIn,
} from "@/components/proactive/agentic-model"

const MODES: AgenticMode[] = ["full", "low", "custom"]
const WRITERS: Writer[] = ["agent", "template"]

// FeatureNow says who writes a feature as things are: why the template does although the
// agent is chosen, and how today's messages went out.
function FeatureNow({ saved, count }: { saved: AgenticFeature; count?: WriterCount }) {
  const { t } = useTranslation()
  if (saved.writer === "template") return null
  const reasons = Object.entries(count?.template ?? {})
  const fromTemplate = reasons.reduce((n, [, c]) => n + c, 0)
  const reason = (r: string) => t(`pages.agent.proactive.agentic.reason_${r}`, r)
  const why = saved.why ?? (count?.last === "budget" ? "budget" : undefined)
  return (
    <>
      {why && (
        <span className="block text-xs text-amber-600 dark:text-amber-400">
          {t(`pages.agent.proactive.agentic.now_${why}`, why)}
        </span>
      )}
      {count && count.agent + fromTemplate > 0 && (
        <span className="text-muted-foreground block text-xs">
          {t("pages.agent.proactive.agentic.today", { agent: count.agent })}
          {fromTemplate > 0 &&
            t("pages.agent.proactive.agentic.today_template", {
              template: fromTemplate,
              reasons: reasons.map(([r, n]) => `${reason(r)} ${n}`).join(", "),
            })}
        </span>
      )}
    </>
  )
}

// CheckWithoutModel says what the background check does while the template writes it, so that
// nobody finds out from a heartbeat that is missing.
function CheckWithoutModel({ sweep, own_tasks }: AgenticSettings["heartbeat"]) {
  const { t } = useTranslation()
  return (
    <>
      <span className="text-muted-foreground block text-xs">
        {t(`pages.agent.proactive.agentic.check_${sweep ? "by_code" : "not_run"}`)}
      </span>
      {own_tasks && (
        <span className="block text-xs text-amber-600 dark:text-amber-400">
          {t("pages.agent.proactive.agentic.check_own_tasks")}
        </span>
      )}
    </>
  )
}

export function AgenticField({
  status,
  draft,
  onChange,
}: {
  status: ProactiveStatus
  draft: AgenticDraft
  onChange: (d: AgenticDraft) => void
}) {
  const { t } = useTranslation()
  const metrics = useQuery({
    queryKey: ["proactive", "metrics", 1],
    queryFn: () => getMetrics(1),
    refetchInterval: 60_000,
    retry: false,
  })
  const skips = metrics.data?.metrics?.budget_skips_today.value
  const tokens = status.voice_tokens_per_notice.toLocaleString()

  return (
    <fieldset className="space-y-2">
      <legend className="text-sm font-medium">
        {t("pages.agent.proactive.agentic.title")}
      </legend>
      <div className="grid gap-2 sm:grid-cols-3">
        {MODES.map((m) => (
          <label
            key={m}
            className="border-border/60 has-checked:border-primary flex cursor-pointer items-start gap-2 rounded-lg border p-3 text-sm"
          >
            <input
              type="radio"
              name="agentic-mode"
              className="accent-primary mt-0.5"
              value={m}
              checked={draft.mode === m}
              onChange={() => onChange({ ...draft, mode: m })}
            />
            <span>
              {t(`pages.agent.proactive.agentic.mode_${m}`)}
              <span className="text-muted-foreground mt-0.5 block text-xs">
                {t(`pages.agent.proactive.agentic.mode_${m}_hint`, { tokens })}
              </span>
            </span>
          </label>
        ))}
      </div>

      <div className="divide-border/60 divide-y rounded-lg border">
        {status.agentic.features
          .filter((f) => f.wired)
          .map((f) => {
            const name = t(`pages.agent.proactive.agentic.feature_${f.feature}`, f.feature)
            const writer = writerIn(draft, f.feature)
            return (
              <div
                key={f.feature}
                className="flex flex-wrap items-center justify-between gap-2 p-3 text-sm"
              >
                <div className="min-w-0">
                  {name}
                  {writer === f.writer && (
                    <FeatureNow
                      saved={f}
                      count={metrics.data?.writers_today?.[f.feature]}
                    />
                  )}
                  {f.feature === "background_check" && writer === "template" && (
                    <CheckWithoutModel {...status.agentic.heartbeat} />
                  )}
                </div>
                <div
                  role="radiogroup"
                  aria-label={name}
                  className="flex shrink-0 gap-3 text-xs"
                >
                  {WRITERS.map((w) => (
                    <label key={w} className="flex cursor-pointer items-center gap-1.5">
                      <input
                        type="radio"
                        name={`agentic-${f.feature}`}
                        className="accent-primary"
                        value={w}
                        checked={writer === w}
                        onChange={() => onChange(choose(draft, f.feature, w))}
                      />
                      {t(`pages.agent.proactive.agentic.writer_${w}`)}
                    </label>
                  ))}
                </div>
              </div>
            )
          })}
      </div>

      {skips && skips.notices > 0 && (
        <p className="text-xs text-amber-600 dark:text-amber-400">
          {t("pages.agent.proactive.agentic.budget_skips", {
            notices: skips.notices,
            heartbeats: skips.heartbeats,
          })}
        </p>
      )}
      <p className="text-muted-foreground text-xs">
        {t("pages.agent.proactive.agentic.always")}
      </p>
      <p className="text-muted-foreground text-xs">
        {t("pages.agent.proactive.agentic.fallback")}
      </p>
    </fieldset>
  )
}
