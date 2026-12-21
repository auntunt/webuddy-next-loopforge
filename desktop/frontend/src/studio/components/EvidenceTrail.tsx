/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { GavelIcon, CheckIcon, XIcon, LightbulbIcon, HelpCircleIcon } from "lucide-react";
import type { CollabEntry, CollabStance } from "../client";
import { plainSummary } from "../state/taskState";
import { splitThreadSource } from "../state/chatShare";
export function EvidenceTrail({ entries }: { entries: CollabEntry[] }) {
  const evidence = entries.filter((entry) => entry.stance);
  if (!evidence.length) return null;
  return (
    <section data-wb="evidence" aria-label="决定依据">
      <header>决定依据</header>
      {evidence.map(
        (entry) =>
          entry.stance && (
            <a
              key={entry.id}
              href={`#entry-${entry.id}`}
              data-wb="evidence-row"
              onClick={(event) => {
                event.preventDefault();
                const target = document.getElementById(`entry-${entry.id}`);
                const thread = target?.closest("details");
                if (thread) thread.open = true;
                target?.focus({ preventScroll: true });
                target?.scrollIntoView({
                  behavior: window.matchMedia("(prefers-reduced-motion: reduce)").matches
                    ? "instant"
                    : "smooth",
                  block: "start",
                });
              }}
            >
              <Stance stance={entry.stance} /> <span>{entry.authorName}</span>
              <span>
                {plainSummary(entry.summary || splitThreadSource(entry.bodyMarkdown).conclusion)}
              </span>
            </a>
          ),
      )}
    </section>
  );
}
const badges = {
  decision: { Icon: GavelIcon, label: "拍板" },
  agree: { Icon: CheckIcon, label: "支持" },
  disagree: { Icon: XIcon, label: "反对" },
  proposal: { Icon: LightbulbIcon, label: "提案" },
  question: { Icon: HelpCircleIcon, label: "疑问" },
};
export function Stance({ stance }: { stance: CollabStance }) {
  const { Icon, label } = badges[stance];
  return (
    <span data-wb="stance" data-stance={stance}>
      <Icon size={12} />
      {label}
    </span>
  );
}
