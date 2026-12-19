interface LoadingNoticeProps {
  label: string;
}

export function LoadingNotice({ label }: LoadingNoticeProps) {
  return (
    <div className="surface-card p-6 text-sm text-[#d0d6e0]" role="status" aria-live="polite">
      <p className="font-medium text-[#f7f8f8]">{label}</p>
      <p className="mt-1 text-xs text-[#8a8f98]">Collecting live telemetry from local and remote interfaces.</p>
    </div>
  );
}

interface EmptyNoticeProps {
  title: string;
  description: string;
  actionLabel?: string;
  onAction?: () => void;
}

export function EmptyNotice({ title, description, actionLabel, onAction }: EmptyNoticeProps) {
  return (
    <div className="surface-card p-5 text-sm">
      <p className="font-medium text-[#f7f8f8]">{title}</p>
      <p className="mt-1 text-xs text-[#8a8f98]">{description}</p>
      {actionLabel && onAction && (
        <button
          type="button"
          onClick={onAction}
          className="mt-3 tap-target inline-flex items-center rounded-md border border-[#23252a] bg-[#141516] px-3 py-1.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
        >
          {actionLabel}
        </button>
      )}
    </div>
  );
}

interface ErrorNoticeProps {
  title: string;
  message: string;
  onRetry?: () => void;
}

export function ErrorNotice({ title, message, onRetry }: ErrorNoticeProps) {
  return (
    <div
      role="alert"
      className="rounded-xl border border-[#eb5757]/40 bg-[#0f1011] p-5 text-sm"
    >
      <p className="font-medium text-[#f7f8f8]">{title}</p>
      <p className="mt-1 font-mono text-xs text-[#d0d6e0]">{message}</p>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="mt-3 tap-target inline-flex items-center rounded-md border border-[#34343a] bg-[#141516] px-3.5 py-1.5 text-xs font-medium text-[#f7f8f8] hover:bg-[#1c1c1f]"
        >
          Retry
        </button>
      )}
    </div>
  );
}
