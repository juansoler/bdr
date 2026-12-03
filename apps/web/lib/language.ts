// lib/language.ts — language preference for the BDR panel.
//
// Supported values: "en" (English) and "es" (Spanish).
// Default is "en" (English). The preference is persisted in localStorage so it
// survives page reloads and browser sessions.
//
// IMPORTANT: this module is imported by client components that Next.js also
// renders on the server during `next build` (static export). Never touch
// `localStorage` at module scope or during the initial render: guard it with
// `typeof window`.

const LANG_KEY = "bdr_language";

export type Language = "en" | "es";

export function isLanguage(value: string | null | undefined): value is Language {
  return value === "en" || value === "es";
}

/** Read the stored language. Safe on the server (returns "en"). */
export function getLanguage(): Language {
  if (typeof window === "undefined") return "en";
  try {
    const stored = window.localStorage.getItem(LANG_KEY);
    return isLanguage(stored) ? stored : "en";
  } catch {
    return "en";
  }
}

/** Persist the language. Safe on the server (no-op). */
export function setLanguage(lang: string): void {
  if (typeof window === "undefined") return;
  const next: Language = isLanguage(lang) ? lang : "en";
  try {
    window.localStorage.setItem(LANG_KEY, next);
  } catch {
    // Storage can be unavailable (private mode / blocked). The in-memory
    // context still switches the language for the current session.
  }
}
