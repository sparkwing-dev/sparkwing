"use client";

import type {
  HostPressureDimension,
  HostPressureSample,
} from "@/lib/resourceObservability";
import { humanBytes, trimFloat } from "@/lib/queue";
import {
  CartesianGrid,
  LineChart,
  Line,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

const tooltipStyle = {
  contentStyle: {
    background: "var(--chart-tooltip)",
    border: "1px solid var(--border)",
    borderRadius: "var(--radius-control)",
    fontSize: 11,
  },
  labelStyle: { color: "var(--muted)" },
};

function elapsedLabel(ms: number): string {
  const seconds = Math.max(Math.round(ms / 1000), 0);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  return `${minutes}m${seconds % 60 ? `${seconds % 60}s` : ""}`;
}

export default function HostPressureChart({
  samples,
  ignoreExternal,
}: {
  samples: HostPressureSample[];
  ignoreExternal?: boolean;
}) {
  const cpu = chartData(samples, "cpu");
  const memory = chartData(samples, "memory");
  if (cpu.length === 0 && memory.length === 0) return null;

  return (
    <div className="space-y-2 rounded-[var(--radius-panel)] border border-[var(--border)] bg-[var(--surface)] p-3">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <div className="text-xs font-bold uppercase tracking-wider text-[var(--foreground)]">
            Live host pressure
          </div>
          <div className="text-[10px] text-[var(--muted)]">
            Held reservations and the admission ceiling come from the budgeted
            ledger. Host reserve and external pressure describe the whole machine. By default,
            external CPU counts against the reserve first.
          </div>
        </div>
        <div className="flex flex-wrap gap-3 text-[10px] text-[var(--muted)]">
          <Legend color="var(--chart-cpu)" label="Held reservations" />
          <Legend color="var(--chart-external)" label="External pressure" />
          <Legend color="var(--chart-host-reserve)" label="Host reserve" />
          <Legend color="var(--chart-capacity)" label="Admission ceiling" />
        </div>
      </div>
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {cpu.length > 0 && (
          <PressureLines
            title="CPU"
            data={cpu}
            formatter={(value) => `${trimFloat(value)} cores`}
          />
        )}
        {memory.length > 0 && (
          <PressureLines title="Memory" data={memory} formatter={humanBytes} />
        )}
      </div>
      <div className="text-[10px] text-[var(--muted)]">
        History starts when this page opens and keeps the latest five minutes.
        A gap marks an unavailable external reading.
      </div>
      {ignoreExternal && (
        <div className="text-[10px] text-[var(--warning)]">
          This daemon displays external pressure and ignores it when admitting work.
        </div>
      )}
    </div>
  );
}

function Legend({
  color,
  label,
}: {
  color: string;
  label: string;
}) {
  return (
    <span className="inline-flex items-center gap-1">
      <span
        className="h-px w-3"
        style={{ background: color }}
      />
      {label}
    </span>
  );
}

interface PressurePoint {
  elapsed: number;
  capacity: number;
  held: number;
  reserved: number;
  external: number | null;
}

function chartData(
  samples: HostPressureSample[],
  key: "cpu" | "memory",
): PressurePoint[] {
  const first = samples[0]?.at ?? 0;
  return samples.flatMap((sample) => {
    const value: HostPressureDimension | null = sample[key];
    if (!value) return [];
    return [
      {
        elapsed: sample.at - first,
        capacity: value.capacity,
        held: value.held,
        reserved: value.reserved,
        external: value.external,
      },
    ];
  });
}

function PressureLines({
  title,
  data,
  formatter,
}: {
  title: string;
  data: PressurePoint[];
  formatter: (value: number) => string;
}) {
  return (
    <div>
      <div className="mb-1 text-[10px] font-bold uppercase tracking-wider text-[var(--muted)]">
        {title}
      </div>
      <div className="rounded-[var(--radius-control)] border border-[var(--border)] bg-[var(--chart-surface)]">
        <ResponsiveContainer width="100%" height={180}>
          <LineChart data={data}>
            <CartesianGrid
              strokeDasharray="3 3"
              stroke="var(--chart-grid)"
            />
            <XAxis
              dataKey="elapsed"
              tickFormatter={elapsedLabel}
              tick={{ fontSize: 9, fill: "var(--chart-tick)" }}
            />
            <YAxis
              tickFormatter={formatter}
              tick={{ fontSize: 9, fill: "var(--chart-tick)" }}
              width={58}
            />
            <Tooltip
              {...tooltipStyle}
              labelFormatter={(value) => elapsedLabel(value as number)}
              formatter={(value) => formatter(Number(value))}
            />
            <Line
              name="Held reservations"
              type="stepAfter"
              dataKey="held"
              stroke="var(--chart-cpu)"
              dot={false}
            />
            <Line
              name="Host reserve"
              type="stepAfter"
              dataKey="reserved"
              stroke="var(--chart-host-reserve)"
              dot={false}
            />
            <Line
              name="External pressure"
              type="stepAfter"
              dataKey="external"
              stroke="var(--chart-external)"
              connectNulls={false}
              dot={false}
            />
            <Line
              name="Admission ceiling"
              type="stepAfter"
              dataKey="capacity"
              stroke="var(--chart-capacity)"
              strokeDasharray="4 3"
              strokeWidth={1}
              dot={false}
            />
          </LineChart>
        </ResponsiveContainer>
      </div>
    </div>
  );
}
