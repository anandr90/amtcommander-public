import { useEffect, useId, useRef, type ComponentPropsWithoutRef, type ReactNode } from 'react';

import {
  Activity, Check, ChevronDown, Info, ExternalLink,
  KeyRound, Monitor, PanelLeft, Pencil, Plus, Power,
  RefreshCw, Server, SquareTerminal, Terminal, TriangleAlert, Trash2, X,
} from 'lucide-react';

const icons = {
  terminal: SquareTerminal,
  serial: Terminal,
  server: Server,
  panel: PanelLeft,
  plus: Plus,
  key: KeyRound,
  desktop: Monitor,
  info: Info,
  power: Power,
  down: ChevronDown,
  close: X,
  check: Check,
  warning: TriangleAlert,
  edit: Pencil,
  trash: Trash2,
  activity: Activity,
  external: ExternalLink,
  refresh: RefreshCw,
};
export type IconName = keyof typeof icons;

export function Icon({ name, className }: { name: IconName; className?: string }) {
  const Glyph = icons[name];
  return <Glyph className={className} size={20} strokeWidth={1.65} aria-hidden="true" />;
}

type ButtonProps = ComponentPropsWithoutRef<'button'> & {
  icon?: IconName;
  variant?: 'primary' | 'quiet' | 'danger';
};

export function Button({ icon, variant, className = '', children, type = 'button', ...props }: ButtonProps) {
  return (
    <button type={type} className={`button ${variant ? `button-${variant}` : ''} ${className}`} {...props}>
      {icon && <Icon name={icon} />}
      {children}
    </button>
  );
}

export type Tone = 'neutral' | 'good' | 'warn' | 'danger';

export function Chip({ tone = 'neutral', children }: { tone?: Tone; children: ReactNode }) {
  return <span className={`chip chip-${tone}`}><span className="chip-dot" />{children}</span>;
}

export function Notice({ title, children, tone = 'neutral' }: { title: string; children?: ReactNode; tone?: Tone }) {
  return (
    <div className={`notice notice-${tone}`} role={tone === 'danger' ? 'alert' : 'status'}>
      <Icon name={tone === 'good' ? 'check' : tone === 'neutral' ? 'info' : 'warning'} />
      <div><strong>{title}</strong>{children && <div className="notice-copy">{children}</div>}</div>
    </div>
  );
}

export function Dialog({ title, onClose, closeDisabled, children }: {
  title: string; onClose: () => void; closeDisabled?: boolean; children: ReactNode;
}) {
  const label = useId();
  const dialog = useRef<HTMLDialogElement>(null);

  useEffect(() => {
    const element = dialog.current;
    element?.showModal();
    return () => element?.close();
  }, []);

  return (
    <dialog ref={dialog} aria-labelledby={label} onCancel={(event) => {
      event.preventDefault();
      if (!closeDisabled) onClose();
    }}>
      <div className="dialog-inner">
        <header className="dialog-heading">
          <h2 id={label}>{title}</h2>
          <Button variant="quiet" className="icon-button" icon="close" aria-label="Close dialog" onClick={onClose} disabled={closeDisabled} />
        </header>
        {children}
      </div>
    </dialog>
  );
}

export function Facts({ rows }: { rows: Array<[string, ReactNode]> }) {
  return <dl className="facts">{rows.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>;
}

const timeFormatter = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' });

export function ObservationTime({ value }: { value?: string | null }) {
  if (!value) return <span className="muted">—</span>;
  const date = new Date(value);
  if (!Number.isFinite(date.getTime()) || date.getUTCFullYear() <= 1) return <span className="muted">—</span>;
  return <time dateTime={value}>{timeFormatter.format(date)}</time>;
}
