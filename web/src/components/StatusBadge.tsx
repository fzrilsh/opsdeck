import { IconCheckCircle, IconClock, IconMinusCircle, IconXCircle } from './Icons';

type Tone = 'green' | 'red' | 'yellow' | 'blue' | 'neutral';

interface StatusBadgeProps {
  label: string;
  tone: Tone;
}

const DOT_COLOR: Record<Tone, string> = {
  green: 'bg-[#27a644]',
  red: 'bg-[#eb5757]',
  yellow: 'bg-[#f0bf00]',
  blue: 'bg-[#4ea7fc]',
  neutral: 'bg-[#8a8f98]',
};

const TEXT_COLOR: Record<Tone, string> = {
  green: 'text-[#d0d6e0]',
  red: 'text-[#f7f8f8]',
  yellow: 'text-[#f7f8f8]',
  blue: 'text-[#d0d6e0]',
  neutral: 'text-[#8a8f98]',
};

const BORDER_COLOR: Record<Tone, string> = {
  green: 'border-[#27a644]/35',
  red: 'border-[#eb5757]/40',
  yellow: 'border-[#f0bf00]/40',
  blue: 'border-[#4ea7fc]/35',
  neutral: 'border-[#23252a]',
};

export function StatusBadge({ label, tone }: StatusBadgeProps) {
  return (
    <span
      className={`inline-flex shrink-0 whitespace-nowrap break-normal items-center gap-1.5 rounded bg-[#141516] border px-2 py-0.5 text-xs font-medium leading-5 ${BORDER_COLOR[tone]} ${TEXT_COLOR[tone]}`}
    >
      <span className={`inline-block size-1.5 rounded-full shrink-0 ${DOT_COLOR[tone]}`} aria-hidden="true" />
      <span>{label}</span>
    </span>
  );
}

interface CiStatusIconProps {
  status: string;
  conclusion: string | null;
}

export function CiStatusIcon({ status, conclusion }: CiStatusIconProps) {
  const value = conclusion ?? status;
  if (conclusion === 'success') {
    return (
      <span
        title="Success"
        className="inline-flex size-7 shrink-0 items-center justify-center rounded-md border border-[#27a644]/35 bg-[#141516] text-[#27a644]"
      >
        <IconCheckCircle className="size-4" />
        <span className="sr-only">Success</span>
      </span>
    );
  }
  if (conclusion === 'failure' || conclusion === 'timed_out') {
    return (
      <span
        title={value}
        className="inline-flex size-7 shrink-0 items-center justify-center rounded-md border border-[#eb5757]/40 bg-[#141516] text-[#eb5757]"
      >
        <IconXCircle className="size-4" />
        <span className="sr-only">{value}</span>
      </span>
    );
  }
  if (conclusion === 'cancelled' || conclusion === 'skipped' || conclusion === 'neutral') {
    return (
      <span
        title={value}
        className="inline-flex size-7 shrink-0 items-center justify-center rounded-md border border-[#23252a] bg-[#141516] text-[#8a8f98]"
      >
        <IconMinusCircle className="size-4" />
        <span className="sr-only">{value}</span>
      </span>
    );
  }
  return (
    <span
      title={value}
      className="inline-flex size-7 shrink-0 items-center justify-center rounded-md border border-[#4ea7fc]/35 bg-[#141516] text-[#4ea7fc]"
    >
      <IconClock className="size-4" />
      <span className="sr-only">{value}</span>
    </span>
  );
}
