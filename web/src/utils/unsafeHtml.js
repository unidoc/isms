// Block-level raw HTML / SVG the WYSIWYG editor can't represent — it would be
// silently dropped on save. Tables are excluded (they round-trip as HTML).
export function hasEditorUnsafeHtml(md) {
  if (!md) return false
  // <div> is intentionally excluded: ProseMirror extracts its text content, so
  // only the wrapper is lost (structural) — not the complete data loss of
  // svg/canvas/iframe etc., which have no node type and vanish entirely.
  // A "<" behind an odd number of backslashes is typed text, not a tag.
  return /(?<!(?<!\\)(?:\\\\)*\\)<\s*(svg|iframe|object|embed|canvas|video|audio|form|style|script|figure|details|section|article|aside|nav)\b/i.test(md)
}
