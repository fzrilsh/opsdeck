interface MeterBarProps {
  label: string;
  valuePercent: number | null;
  detail: string;
  stackOnMobile?: boolean;
}

export function MeterBar({ label, valuePercent, detail, stackOnMobile = false }: MeterBarProps) {
  const clamped = valuePercent === null ? 0 : Math.max(0, Math.min(100, valuePercent));
  const barColor =
    clamped >= 88
      ? 'bg-[#eb5757]'
      : clamped >= 75
        ? 'bg-[#f0bf00]'
        : 'bg-[#4ea7fc]';

  return (
    <div className="space-y-1.5">
      <div
        className={
          stackOnMobile
            ? 'flex flex-col gap-0.5 sm:flex-row sm:items-baseline sm:justify-between sm:gap-2 text-xs'
            : 'flex items-baseline justify-between gap-2 text-xs'
        }
      >
        <span className="min-w-0 truncate text-[#8a8f98] font-medium" title={label}>
          {label}
        </span>
        <span className="shrink-0 font-mono tabular-nums text-[#d0d6e0]">{detail}</span>
      </div>
      <div className="h-1.5 w-full rounded-full bg-[#1c1c1f] overflow-hidden" aria-hidden="true">
        <div
          className={`h-full rounded-full transition-[width] duration-200 ${barColor}`}
          style={{ width: `${clamped}%` }}
        />
      </div>
    </div>
  );
}
