// copyText writes text to the clipboard using the Clipboard API when available,
// falling back to a temporary textarea and document.execCommand("copy").
export async function copyText(text) {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch {
      // Fall through to execCommand fallback.
    }
  }
  const field = document.createElement("textarea");
  field.value = text;
  field.setAttribute("readonly", "");
  field.style.position = "fixed";
  field.style.opacity = "0";
  document.body.appendChild(field);
  field.select();
  let ok = false;
  try {
    ok = Boolean(document.execCommand?.("copy"));
  } finally {
    document.body.removeChild(field);
  }
  if (!ok) throw new Error("clipboard unavailable");
}
