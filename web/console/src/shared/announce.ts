/** Speaks text through the shell's one polite live region. */
export function announce(text: string) {
  window.dispatchEvent(new CustomEvent("hk-console-announce", { detail: text }));
}
