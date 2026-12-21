/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { ChevronDownIcon } from "lucide-react";
import { PANEL } from "../state/canvas";
import type { Studio } from "../state/useStudioCanvas";

/** Segmented 1-click switch for the central hub: active local agent (e.g. Codex / Claude) | hub or 2nd agent | +N */
export function AgentSwitch({ s }: { s: Studio }) {
  const activeLocal =
    s.device.role === "local"
      ? s.device
      : (s.localAgents.find((d) => d.status !== "offline") ?? s.localAgents[0]!);
  const second =
    s.hub ??
    s.localAgents.find((d) => d.id !== activeLocal.id && d.status !== "offline") ??
    s.devices.find((d) => d.id !== activeLocal.id);
  const quick = second ? [activeLocal, second] : [activeLocal];
  const more = s.devices.length - quick.length;
  return (
    <div data-wb="agent-switch" role="group" aria-label="AI 与设备">
      {quick.map((d) => (
        <button
          type="button"
          key={d.id}
          aria-pressed={s.device.id === d.id}
          data-status={d.status}
          disabled={d.status === "offline"}
          onClick={() => s.setDeviceId(d.id)}
        >
          <i aria-hidden="true" />
          <span>{d.label}</span>
        </button>
      ))}
      {more > 0 && (
        <button
          type="button"
          aria-label="切换其他本机或远程 Agent"
          onClick={() => s.setPanel(PANEL.agent)}
        >
          +{more}
        </button>
      )}
    </div>
  );
}

/** Compact pill for the bottom composer. */
export function AgentPill({ s }: { s: Studio }) {
  const hasRemote = s.remoteDevices.length > 0;
  return (
    <label data-wb="agent-pill" data-status={s.device.status}>
      <i aria-hidden="true" />
      交给
      <select
        aria-label="选择执行 Agent"
        value={s.device.id}
        onChange={(e) => s.setDeviceId(e.target.value)}
      >
        <optgroup label="本机 Agent">
          {s.localAgents.map((d) => (
            <option key={d.id} value={d.id} disabled={d.status === "offline"}>
              {d.label}
              {d.status === "offline" ? " · 未就绪" : ""}
            </option>
          ))}
        </optgroup>
        {hasRemote && (
          <optgroup label="远程设备">
            {s.remoteDevices.map((d) => (
              <option key={d.id} value={d.id} disabled={d.status === "offline"}>
                {d.label}
                {d.status === "offline" ? " · 离线" : d.status === "busy" ? " · 忙碌" : ""}
              </option>
            ))}
          </optgroup>
        )}
      </select>
      <ChevronDownIcon size={12} aria-hidden="true" />
    </label>
  );
}
