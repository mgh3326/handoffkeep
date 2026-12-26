/** A random id: a fresh idempotency key for one user intent, or a local row's
 * id. randomUUID needs a secure context; the capture harness serves the bundle
 * over plain http, so fall back to random hex there. */
export function randomID(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return crypto.randomUUID();
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
}
