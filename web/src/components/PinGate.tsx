import { useState, type FormEvent } from 'react';
import { loginWithPin } from '../lib/api';

interface PinGateProps {
  onAuthenticated: () => void;
}

export function PinGate({ onAuthenticated }: PinGateProps) {
  const [pin, setPin] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    if (!pin.trim()) {
      setError('Enter your access PIN.');
      return;
    }
    setSubmitting(true);
    setError(null);
    try {
      const res = await loginWithPin(pin.trim());
      if (res.authenticated) {
        onAuthenticated();
      } else {
        setError('Invalid access PIN.');
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Unable to verify PIN.');
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <main className="min-h-dvh bg-[#08090a] text-[#f7f8f8] flex items-center justify-center p-6">
      <section className="surface-card w-full max-w-sm p-6 sm:p-8" aria-labelledby="pin-title">
        <div className="mb-6">
          <p className="font-mono text-xs text-[#8a8f98] tracking-tight">opsdeck</p>
          <h1 id="pin-title" className="mt-1 text-2xl font-semibold tracking-tight text-[#f7f8f8]">
            Unlock OpsDeck
          </h1>
          <p className="mt-2 text-sm text-[#d0d6e0]">
            Enter your OpsDeck access PIN to inspect hosts, containers, and GitHub activity.
          </p>
        </div>

        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label
              htmlFor="opsdeck-pin"
              className="block text-xs font-medium text-[#d0d6e0] mb-1.5"
            >
              Access PIN
            </label>
            <input
              id="opsdeck-pin"
              name="pin"
              type="password"
              inputMode="numeric"
              autoComplete="current-password"
              autoFocus
              value={pin}
              onChange={(e) => setPin(e.target.value)}
              placeholder="Access PIN"
              className="w-full min-h-[44px] rounded-md bg-[#141516] border border-[#23252a] px-3.5 text-base font-mono text-[#f7f8f8] placeholder:text-[#8a8f98]"
            />
          </div>

          {error && (
            <div
              role="alert"
              className="rounded-md border border-[#eb5757]/40 bg-[#eb5757]/10 px-3 py-2.5 text-xs text-[#f7f8f8]"
            >
              {error}
            </div>
          )}

          <button type="submit" disabled={submitting} className="btn-primary w-full text-sm">
            {submitting ? 'Verifying PIN...' : 'Unlock OpsDeck'}
          </button>
        </form>
      </section>
    </main>
  );
}
