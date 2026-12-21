/* oxlint-disable t3code/no-untranslated-copy -- Webuddy Chinese-first collaboration surface */
import { useEffect, useState } from "react";
import { webuddyCompanionApi as api, type CollabDevices } from "../client";
const symbols = { allowed: "●", conditional: "◐", denied: "·", unknown: "?" };
const labels = { allowed: "允许", conditional: "有条件允许", denied: "禁止", unknown: "未知" };
export function AgentBoundaryMatrix({ base }: { base: string }) {
  const [data, setData] = useState<CollabDevices | null>(null);
  const [selected, setSelected] = useState<{ deviceId: string; columnId: string } | null>(null);
  const [error, setError] = useState("");
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- reads live device authorization from Companion while settings is mounted
  useEffect(() => {
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    const read = async () => {
      try {
        const result = await api.fetchCollabDevices(base);
        if (active) {
          setData(result);
          setError("");
        }
      } catch (e) {
        if (active) setError(e instanceof Error ? e.message : String(e));
      }
      if (active) timer = setTimeout(() => void read(), 15000);
    };
    void read();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [base]);
  const selectedDevice = data?.devices.find((device) => device.id === selected?.deviceId);
  const selectedColumn = data?.columns.find((column) => column.id === selected?.columnId);
  const selectedCell = selectedColumn && selectedDevice?.cells[selectedColumn.id];
  return (
    <section data-wb="matrix">
      {error && <p role="alert">设备状态获取失败：{error}</p>}
      {!data ? (
        <p>正在读取设备权限…</p>
      ) : (
        <>
          <table>
            <caption>
              设备权限 ·{" "}
              {Number.isNaN(Date.parse(data.updatedAt))
                ? data.updatedAt
                : new Date(data.updatedAt).toLocaleTimeString("zh-CN", {
                    hour: "2-digit",
                    minute: "2-digit",
                    second: "2-digit",
                  })}
              <p data-wb="matrix-legend">
                <span>{symbols.allowed} 允许</span>
                <span>{symbols.conditional} 有条件</span>
                <span>{symbols.denied} 禁止</span>
                <span>{symbols.unknown} 未知</span>
              </p>
            </caption>
            <thead>
              <tr>
                <th scope="col">设备</th>
                {data.columns.map((column) => (
                  <th key={column.id} scope="col" data-external={column.external}>
                    {column.label}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {data.devices.map((device) => (
                <tr key={device.id}>
                  <th scope="row">
                    {device.name}
                    <small>
                      {{ online: "在线", offline: "离线", busy: "忙碌" }[device.status]} ·{" "}
                      {device.os} · {device.arch}
                    </small>
                  </th>
                  {data.columns.map((column) => {
                    const cell = device.cells[column.id];
                    const state = cell?.state ?? "unknown";
                    return (
                      <td key={column.id} data-external={column.external}>
                        <button
                          type="button"
                          aria-label={`${device.name} · ${column.label}：${labels[state]}`}
                          aria-expanded={
                            selected?.deviceId === device.id && selected.columnId === column.id
                          }
                          onClick={() =>
                            setSelected(
                              selected?.deviceId === device.id && selected.columnId === column.id
                                ? null
                                : { deviceId: device.id, columnId: column.id },
                            )
                          }
                        >
                          <span aria-hidden="true">{symbols[state]}</span>
                        </button>
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
          {selectedDevice && selectedColumn && (
            <p role="status">
              {selectedDevice.name} · {selectedColumn.label}：
              {labels[selectedCell?.state ?? "unknown"]} ·{" "}
              {selectedCell?.explanation || "尚未获取权限说明"}
            </p>
          )}
          {data.devices.length === 0 && <p>尚无设备接入</p>}
        </>
      )}
    </section>
  );
}
