import { useState, type FormEvent } from "react";
import { Eye, EyeOff, KeyRound, TriangleExclamationPoint } from "lucide-react";

import { Panel } from "@/components/ui/glassy-dashboard";
import { verifyToken, type HealthResponse } from "@/lib/hub";
import { Status, ViewHead } from "./parts";

export function ConnectView({
  health,
  initialError,
  onConnected,
}: {
  health: HealthResponse | null;
  initialError: string | null;
  onConnected: (token: string) => void;
}) {
  const [value, setValue] = useState("");
  const [reveal, setReveal] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(initialError);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const candidate = value.trim();
    if (!candidate) {
      setError("Enter the SmartHome API Bearer token.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await verifyToken(candidate);
      setValue("");
      onConnected(candidate);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Authentication failed");
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <ViewHead
        title="Smart Home"
        description="Authenticate with the hub Bearer token to open the live dashboard."
        actions={
          health ? (
            <Status tone={health.backend_ok ? "teal" : "coral"}>
              {health.backend_ok
                ? health.serial_online
                  ? "Hub ready · Arduino online"
                  : "Hub ready · waiting for Arduino"
                : "Hub unavailable"}
            </Status>
          ) : (
            <Status tone="ink">Checking hub…</Status>
          )
        }
      />

      <div className="sh-connect-wrap">
        <Panel
          title="Hub authentication"
          subtitle="Kept strictly in memory for this tab — never saved to browser storage or URLs"
          action={
            <span className="gd-list-icon sh-panel-icon" aria-hidden="true">
              <KeyRound />
            </span>
          }
        >
          <form className="sh-connect-form" onSubmit={submit} autoComplete="off">
            <label className="sh-connect-label" htmlFor="sh-bearer-input">
              API Bearer token (<code>SMARTHOME_API_TOKEN</code>)
            </label>
            <div className="sh-connect-field">
              <input
                id="sh-bearer-input"
                type={reveal ? "text" : "password"}
                value={value}
                onChange={(e) => setValue(e.target.value)}
                placeholder="Paste Bearer token…"
                spellCheck={false}
                autoCapitalize="off"
                autoCorrect="off"
                autoFocus
                disabled={busy}
              />
              <button
                type="button"
                className="gd-icon-button"
                aria-label={reveal ? "Hide token" : "Show token"}
                onClick={() => setReveal((r) => !r)}
              >
                {reveal ? <EyeOff aria-hidden="true" /> : <Eye aria-hidden="true" />}
              </button>
            </div>

            {error && (
              <p className="sh-connect-error" role="alert">
                <TriangleExclamationPoint aria-hidden="true" />
                <span>{error}</span>
              </p>
            )}

            <div className="sh-actions">
              <button type="submit" className="gd-primary" disabled={busy || !value.trim()}>
                {busy ? "Verifying…" : "Connect"}
              </button>
            </div>
          </form>
        </Panel>
      </div>
    </>
  );
}
