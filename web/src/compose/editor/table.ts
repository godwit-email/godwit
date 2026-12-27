// CSSOM normalizes spreadsheet colors to rgb() or a keyword. Only opaque colors:
// neither hidden text nor CSS functions like var() and url() belong in a draft.
export function cellColor(value: unknown): value is string {
  return (
    typeof value === "string" &&
    /^(?:#[0-9a-f]{3}(?:[0-9a-f]{3})?|rgb\(\d{1,3}, ?\d{1,3}, ?\d{1,3}\)|black|white|red|green|blue|yellow|gray|grey|navy|teal|purple|orange|silver|maroon|olive|aqua|fuchsia|lime)$/i.test(
      value,
    )
  );
}

// Keep a complete grid only. A merged cell can report a width different from
// the sum of its columns. Limit both the expansion of <col span> and the size
// of a table supplied in a Slate clipboard fragment.
const maxColumns = 256;

export function columnWidth(raw: string): number | undefined {
  const m = /^(\d{1,5}(?:\.\d+)?)(px|pt)?$/i.exec(raw.trim());
  if (!m) return;
  const px = Math.round(Number(m[1]) * (m[2]?.toLowerCase() === "pt" ? 4 / 3 : 1));
  if (px >= 1 && px <= 4096) return px;
}

export function columnLayout(value: unknown) {
  if (!Array.isArray(value) || !value.length || value.length > maxColumns) return;
  const widths: number[] = [];
  let width = 0;
  for (const px of value) {
    if (!Number.isInteger(px) || px < 1 || px > 4096) return;
    width += px;
    if (width > 32768) return;
    widths.push(px);
  }
  return { widths, width };
}

export function readColumns(table: HTMLTableElement) {
  const first = table.rows[0];
  if (!first) return;
  const count = Array.from(first.cells).reduce((n, c) => n + c.colSpan, 0);
  if (count > maxColumns) return;
  const widths: number[] = [];
  for (const col of table.querySelectorAll<HTMLTableColElement>(":scope > colgroup > col")) {
    if (widths.length + col.span > count) return;
    for (let i = 0; i < col.span; i++) widths.push(Number(col.width));
  }
  if (widths.length === count && columnLayout(widths)) return widths;
  // Some spreadsheets set widths on individual cells instead of using <col>.
  for (const row of table.rows) {
    if (row.cells.length !== count) continue;
    const cells = Array.from(row.cells);
    if (cells.some((cell) => cell.colSpan !== 1)) continue;
    const layout = columnLayout(cells.map((cell) => Number(cell.width)));
    if (layout) return layout.widths;
  }
}

const sides = ["Top", "Right", "Bottom", "Left"] as const;
type Edge = `border${(typeof sides)[number]}`;

// Use longhands so a shorthand, one edge, and four independent declarations
// all follow the same path. Missing sides of a ruled cell stay unruled.
function readBorders(style: CSSStyleDeclaration) {
  const edges: Record<string, string> = {};
  for (const side of sides) {
    const key: Edge = `border${side}`;
    const line = style[`${key}Style`];
    const width = style[`${key}Width`];
    const color = style[`${key}Color`].replace(/^windowtext$/i, "black");
    if (!line && !width && !color) continue;
    if (
      !line ||
      line === "none" ||
      line === "hidden" ||
      color === "transparent" ||
      Number.parseFloat(width) === 0
    ) {
      edges[key] = "none";
    } else {
      edges[key] = `${width || "1px"} ${line} ${color || "currentcolor"}`;
    }
  }
  return edges;
}

// Excel puts gridlines in class rules and individual cell overrides inline. Parse the
// rules without attaching the sheet, and keep only borders from simple class selectors.
export function classBorders(doc: Document) {
  const classes = new Map<string, { order: number; css: string }[]>();
  if (typeof CSSStyleSheet === "undefined" || !CSSStyleSheet.prototype.replaceSync) return classes;
  let order = 0;
  for (const style of doc.querySelectorAll("style")) {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync(style.textContent ?? "");
    for (const rule of sheet.cssRules) {
      if (!(rule instanceof CSSStyleRule)) continue;
      const name = /^\.([\w-]+)$/.exec(rule.selectorText)?.[1];
      if (!name) continue;
      const css = Array.from(rule.style)
        .filter((prop) =>
          /^border(?:-(?:top|right|bottom|left))?(?:-(?:color|style|width))?$/.test(prop),
        )
        .map((prop) => `${prop}:${rule.style.getPropertyValue(prop)};`)
        .join("");
      if (!css) continue;
      const rules = classes.get(name) ?? [];
      rules.push({ order: order++, css });
      classes.set(name, rules);
    }
  }
  return classes;
}

export function borderStyle(value: object) {
  const source =
    value instanceof CSSStyleDeclaration ? readBorders(value) : (value as Record<string, unknown>);
  const edges: Record<string, string> = {};
  for (const side of sides) {
    const key = `border${side}`;
    const value = source[key];
    if (typeof value !== "string" || value.length > 80) continue;
    if (value === "none") {
      edges[key] = "none";
      continue;
    }
    const m =
      /^(thin|medium|thick|\d{1,2}(?:\.\d{1,6})?(?:px|pt)) (solid|dotted|dashed|double) (.+)$/.exec(
        value,
      );
    if (!m || Number.parseFloat(m[1]) > 12 || !(cellColor(m[3]) || m[3] === "currentcolor"))
      continue;
    edges[key] = value;
  }
  if (!Object.keys(edges).length) return {};
  for (const side of sides) edges[`border${side}`] ??= "none";
  return edges;
}

export function borderCSS(edges: Record<string, string>) {
  if (!edges.borderTop) return "border: 1px solid #999";
  if (sides.every((side) => edges[`border${side}`] === edges.borderTop)) {
    const border =
      edges.borderTop === "1px solid rgb(153, 153, 153)" ? "1px solid #999" : edges.borderTop;
    return `border: ${border}`;
  }
  return sides.map((side) => `border-${side.toLowerCase()}: ${edges[`border${side}`]}`).join("; ");
}
