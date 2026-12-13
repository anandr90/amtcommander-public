import { useEffect, useId, useState } from 'react';
import { Activity, ArrowDownUp, Cpu, MemoryStick } from 'lucide-react';
import { api, RequestError, type MachineTelemetry, type TelemetryMinutes } from '../api';
import './telemetry.css';

type Samples = Array<number | null>;
type TelemetryResult =
  | { status: 'loading' | 'unconfigured' | 'unavailable' | 'removed' }
  | { status: 'ready'; data: MachineTelemetry; refreshFailed: boolean };

const pollMs = 30_000;
const ranges = [{ value: 15, label: '15m' }, { value: 60, label: '1h' }] as const;
const timestamp = new Intl.DateTimeFormat(undefined, {
  month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', timeZoneName: 'short',
});
const windowTime = new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' });

function validReading(data: MachineTelemetry | undefined, minutes: TelemetryMinutes): data is MachineTelemetry {
  return Boolean(data && typeof data.hostMapped === 'boolean' && data.minutes === minutes && data.step === 60 &&
    Number.isFinite(data.end) && data.end > 0 && Number.isFinite(new Date(data.end * 1000).getTime()) &&
    (data.iface === undefined || typeof data.iface === 'string') &&
    [data.cpu, data.mem, data.rx, data.tx, data.power, data.age].every((series) =>
      Array.isArray(series) && series.length === minutes + 1 &&
      series.every((sample) => sample === null || Number.isFinite(sample) && sample >= 0)));
}

function useTelemetry(machineId: string, minutes: TelemetryMinutes) {
  const [result, setResult] = useState<TelemetryResult>({ status: 'loading' });

  useEffect(() => {
    const owner = new AbortController();
    let nextPoll: ReturnType<typeof setTimeout>;
    async function poll() {
      try {
        const data = await api.telemetry(machineId, minutes, owner.signal);
        if (!validReading(data, minutes)) throw new Error('Invalid telemetry response');
        if (!owner.signal.aborted) setResult({ status: 'ready', data, refreshFailed: false });
      } catch (error) {
        if (owner.signal.aborted) return;
        const status = error instanceof RequestError ? error.status : undefined;
        if (status === 503) setResult({ status: 'unconfigured' });
        else if (status === 404) setResult({ status: 'removed' });
        else if (status === 401 || status === 403) setResult({ status: 'unavailable' });
        else setResult((previous) => previous.status === 'ready'
          ? { ...previous, refreshFailed: true }
          : { status: 'unavailable' });
      } finally {
        if (!owner.signal.aborted) nextPoll = setTimeout(() => void poll(), pollMs);
      }
    }
    void poll();
    return () => {
      owner.abort();
      clearTimeout(nextPoll);
    };
  }, [machineId, minutes]);

  return result;
}

interface PlotSeries {
  samples: Samples;
  color: 'cpu' | 'memory' | 'receive' | 'send';
}

type Point = readonly [number, number];

function plotRuns(samples: Samples, max: number): Point[][] {
  const result: Point[][] = [];
  let run: Point[] | undefined;
  for (const [index, value] of samples.entries()) {
    if (value === null) {
      run = undefined;
      continue;
    }
    if (!run) {
      run = [];
      result.push(run);
    }
    const x = 2 + 176 * index / (samples.length - 1);
    const y = 28 - 26 * Math.min(value, max) / max;
    run.push([x, y]);
  }
  return result;
}

function HistoryPlot({ series, max, label }: { series: PlotSeries[]; max: number; label: string }) {
  const plotId = useId();
  if (series.every(({ samples }) => samples.every((sample) => sample === null))) {
    return <div className="telemetry-plot telemetry-plot-empty">No samples</div>;
  }
  return (
    <svg className="telemetry-plot" viewBox="0 0 180 30" preserveAspectRatio="none" role="img" aria-label={label}>
      <defs>
        {series.filter(({ color }) => color !== 'send').map(({ color }) => (
          <linearGradient key={color} id={`${plotId}-${color}`} className={`telemetry-line-${color}`}
            x2="0" y2="1" gradientUnits="objectBoundingBox">
            <stop offset="0%" stopOpacity=".37" />
            <stop offset="100%" stopOpacity=".02" />
          </linearGradient>
        ))}
      </defs>
      <path className="telemetry-baseline" d="M0 29H180" vectorEffect="non-scaling-stroke" />
      {series.map(({ samples, color }) => (
        <g key={color} className={`telemetry-line-${color}`}>
          {plotRuns(samples, max).map(([first, ...rest], index) => {
            if (rest.length === 0) {
              return <circle key={index} className="telemetry-dot" cx={first[0]} cy={first[1]} r="1.5" />;
            }
            const end = rest[rest.length - 1];
            const points = [first, ...rest].map(([x, y]) => `${x.toFixed(2)},${y.toFixed(2)}`).join(' ');
            return (
              <g key={index}>
                {color !== 'send' && <polygon fill={`url(#${plotId}-${color})`} points={`${first[0]},29 ${points} ${end[0]},29`} />}
                <polyline className="telemetry-line" points={points} vectorEffect="non-scaling-stroke" />
              </g>
            );
          })}
        </g>
      ))}
    </svg>
  );
}

function last(samples: Samples) {
  return samples.at(-1) ?? null;
}

function transfer(value: number) {
  return value.toFixed(value < 1 ? 2 : 1);
}

function readout(value: number | null, format: (number: number) => string) {
  return value === null ? '—' : format(value);
}

function MetricCard({ title, detail, samples, color, minutes }: {
  title: string;
  detail: string;
  samples: Samples;
  color: 'cpu' | 'memory';
  minutes: TelemetryMinutes;
}) {
  const value = last(samples);
  const Icon = color === 'cpu' ? Cpu : MemoryStick;
  return (
    <div className="telemetry-card">
      <h4><Icon size={15} aria-hidden="true" />{title}</h4>
      <div className="telemetry-readout" title={value === null ? 'No sample at the end of this window' : undefined}>
        {readout(value, (number) => number.toFixed(1))}<small>%</small>
      </div>
      <HistoryPlot label={`${title} over ${minutes} minutes, percent`} max={100} series={[{ samples, color }]} />
      <p className="telemetry-note">{detail}</p>
    </div>
  );
}

function NetworkCard({ data }: { data: MachineTelemetry }) {
  const maximum = Math.max(1, ...data.rx.map((n) => n ?? 0), ...data.tx.map((n) => n ?? 0)) * 1.05;
  const rx = last(data.rx);
  const tx = last(data.tx);
  return (
    <div className="telemetry-card telemetry-card-network">
      <h4><ArrowDownUp size={15} aria-hidden="true" />Network I/O</h4>
      <div className="telemetry-readout" title={rx === null ? 'No receive sample at the end of this window' : undefined}>
        {readout(rx, transfer)}<small>↓ Mb/s</small>
      </div>
      <HistoryPlot
        label={`Network over ${data.minutes} minutes in megabits per second. Receive is solid and send is dashed.`}
        max={maximum} series={[{ samples: data.rx, color: 'receive' }, { samples: data.tx, color: 'send' }]} />
      <p className="telemetry-note" title={tx === null ? 'No send sample at the end of this window' : undefined}>
        ↑ {readout(tx, transfer)} Mb/s{data.iface && <> · <code>{data.iface}</code></>}
      </p>
    </div>
  );
}

function powerState(sample: number | null) {
  switch (sample) {
    case 1: return 'On';
    case 0: return 'Off';
    case 2: return 'Sleep';
    default: return 'Unknown';
  }
}

function formatAge(value: number | null) {
  if (value === null) return 'No sample';
  const elapsed = Math.floor(value);
  if (elapsed < 60) return `${elapsed}s ago`;
  if (elapsed < 3600) return `${Math.floor(elapsed / 60)}m ${elapsed % 60}s ago`;
  return `${Math.floor(elapsed / 3600)}h ${Math.floor(elapsed % 3600 / 60)}m ago`;
}

function PowerHistory({ data }: { data: MachineTelemetry }) {
  const power = data.power.map(powerState);
  const end = new Date(data.end * 1000);
  const currentPower = power.at(-1);
  const counts = ['On', 'Off', 'Sleep', 'Unknown'].map((state) => {
    const count = power.filter((value) => value === state).length;
    return count > 0 ? `${count} ${state.toLowerCase()}` : '';
  }).filter(Boolean).join(', ');
  return (
    <div className="telemetry-amt">
      <div className="telemetry-power-summary">
        <h4>AMT power history</h4>
        <div className="telemetry-power">
          <strong data-state={currentPower?.toLowerCase()}>{power.every((state) => state === 'Unknown') ? 'No samples' : currentPower}</strong>
          <span className="telemetry-band" role="img" aria-label={`Power over ${data.minutes} minutes, samples: ${counts}`}>
            {power.map((state, index) => <i key={index} data-state={state.toLowerCase()} aria-hidden="true" />)}
          </span>
        </div>
      </div>
      <div className="telemetry-verification-summary">
        <h4>Last AMT verification</h4>
        <div className="telemetry-verification-age">
          <strong>{formatAge(last(data.age))}</strong>
          <p className="telemetry-note">At window end</p>
        </div>
      </div>
      <p className="telemetry-note telemetry-window">Updated · <time dateTime={end.toISOString()} title={timestamp.format(end)}>{windowTime.format(end)}</time></p>
    </div>
  );
}

const stateMessages = {
  loading: 'Loading telemetry…',
  unconfigured: 'Machine telemetry is not configured.',
  unavailable: 'Machine telemetry is temporarily unavailable.',
  removed: 'This machine is no longer in the fleet.',
};

function TelemetryHistory({ machineId, minutes }: { machineId: string; minutes: TelemetryMinutes }) {
  const result = useTelemetry(machineId, minutes);
  if (result.status !== 'ready') {
    return <p className="telemetry-message" role="status">{stateMessages[result.status]}</p>;
  }

  const { data, refreshFailed } = result;
  return (
    <>
      {refreshFailed && <p className="telemetry-message" role="status">Could not refresh telemetry. Showing the last available window.</p>}
      {data.hostMapped ? (
        <div className="telemetry-metrics">
          <MetricCard title="CPU usage" detail="5 min average" samples={data.cpu} color="cpu" minutes={minutes} />
          <MetricCard title="Memory used" detail="Of total memory" samples={data.mem} color="memory" minutes={minutes} />
          <NetworkCard data={data} />
        </div>
      ) : <p className="telemetry-message">CPU, memory, and network metrics are not mapped for this machine.</p>}
      <PowerHistory data={data} />
    </>
  );
}

export function ConsoleTelemetry({ machineId, hidden }: { machineId: string; hidden: boolean }) {
  const [minutes, setMinutes] = useState<TelemetryMinutes>(60);
  const heading = useId();
  return (
    <section className="console-telemetry" aria-labelledby={heading} hidden={hidden}>
      <header className="telemetry-header">
        <h3 id={heading}>Machine telemetry</h3>
        <p className="telemetry-source"><Activity size={14} aria-hidden="true" />Prometheus</p>
        <div className="telemetry-ranges" role="group" aria-label="History window">
          {ranges.map((range) => (
            <button key={range.value} type="button" aria-pressed={minutes === range.value}
              onClick={() => setMinutes(range.value)}>{range.label}</button>
          ))}
        </div>
      </header>
      {!hidden && <TelemetryHistory key={`${machineId}/${minutes}`} machineId={machineId} minutes={minutes} />}
    </section>
  );
}
