import { createContext, useLayoutEffect, useState } from "react";
import { cellColor, colorKey } from "./table";

// These overrides belong only to the rendered table, never to the Slate value.
// In filled cells an initial custom property makes the leaf's var() use its fallback.
export const tablePaint =
  "dark:[--compose-table-ink:var(--foreground)] [&_blockquote]:text-inherit! [&_a]:text-inherit!";

function luminance(color: string) {
  const hex = colorKey(color);
  const channel = (offset: number) => {
    const v = Number.parseInt(hex.slice(offset, offset + 2), 16) / 255;
    return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(0) + 0.7152 * channel(2) + 0.0722 * channel(4);
}

const midnight = luminance("#0a0a0a");
export const TableCanvas = createContext(midnight);

// applyTheme writes the palette to the root, including when the system changes
// appearance. Read it once per editor or preview without measuring every cell.
function canvas() {
  const root = document.documentElement;
  if (!root.classList.contains("dark")) return midnight;
  const token = root.style.getPropertyValue("--background").trim();
  const color = token.replace(/^rgb\((\d+) (\d+) (\d+) \/ 1\)$/, "rgb($1, $2, $3)");
  return cellColor(color) ? luminance(color) : midnight;
}

export function useTableCanvas() {
  const [value, setValue] = useState(canvas);
  useLayoutEffect(() => {
    const observer = new MutationObserver(() => setValue(canvas()));
    observer.observe(document.documentElement, { attributeFilter: ["class", "style"] });
    return () => observer.disconnect();
  }, []);
  return value;
}

// Only the dark table defines --compose-table-ink. Keep the source ink where
// its contrast reaches 4.5:1 for text or 3:1 for lines.
export function canvasInk(color: string, background: number, ratio = 4.5) {
  if (!cellColor(color)) return color; // currentcolor borders follow the cell.
  const ink = luminance(color);
  const contrast = (Math.max(ink, background) + 0.05) / (Math.min(ink, background) + 0.05);
  return contrast < ratio ? `var(--compose-table-ink, ${color})` : color;
}

export function paintCell(style: Record<string, string>, background: number) {
  if (style.backgroundColor) {
    style["--compose-table-ink"] = "initial";
    style.color ??= "black";
    return;
  }
  if (style.color) style.color = canvasInk(style.color, background);
  for (const edge of ["borderTop", "borderRight", "borderBottom", "borderLeft"]) {
    if (style[edge])
      style[edge] = style[edge].replace(
        /^(\S+ \S+ )(.+)$/,
        (_match, line, color) => line + canvasInk(color, background, 3),
      );
  }
}
