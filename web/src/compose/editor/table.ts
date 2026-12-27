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

const namedColors: Record<string, string> = {
  black: "000000",
  white: "ffffff",
  red: "ff0000",
  green: "008000",
  blue: "0000ff",
  yellow: "ffff00",
  gray: "808080",
  grey: "808080",
  navy: "000080",
  teal: "008080",
  purple: "800080",
  orange: "ffa500",
  silver: "c0c0c0",
  maroon: "800000",
  olive: "808000",
  aqua: "00ffff",
  fuchsia: "ff00ff",
  lime: "00ff00",
};

// Compare the different opaque spellings CSSOM can return without using canvas or a live document.
export function colorKey(value: string) {
  const lower = value.trim().toLowerCase();
  if (Object.hasOwn(namedColors, lower)) return namedColors[lower];
  if (/^#[a-f0-9]{3}$/.test(lower)) return [...lower.slice(1)].map((c) => c + c).join("");
  if (/^#[a-f0-9]{6}$/.test(lower)) return lower.slice(1);
  const rgb = /^rgb\((\d{1,3}), ?(\d{1,3}), ?(\d{1,3})\)$/.exec(lower);
  return rgb
    ? rgb
        .slice(1)
        .map((c) => Number(c).toString(16).padStart(2, "0"))
        .join("")
    : lower;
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

function logicalColumnCount(table: HTMLTableElement) {
  const occupied = new Array<number>(maxColumns).fill(0);
  let group: HTMLElement | null = null;
  let count = 0;
  let index = 0;
  for (const row of table.rows) {
    if (group !== row.parentElement) {
      // Compose serializes all rows in one tbody. A span clipped by a source
      // row group might occupy further columns after serialization.
      if (occupied.some((end) => end > index)) return;
      group = row.parentElement;
    }
    let column = 0;
    for (const cell of row.cells) {
      while (occupied[column] > index) column++;
      const end = column + cell.colSpan;
      if (end > maxColumns || cell.rowSpan === 0) return;
      for (; column < end; column++) {
        if (occupied[column] > index) return; // Overlapping spans have no reliable layout.
        occupied[column] = index + cell.rowSpan;
      }
      count = Math.max(count, end);
    }
    index++;
  }
  return count;
}

export function readColumns(table: HTMLTableElement) {
  const count = logicalColumnCount(table);
  if (!count) return;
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
const borderProperties = sides.flatMap((side) =>
  ["width", "style", "color"].map((part) => `border-${side.toLowerCase()}-${part}`),
);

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

// Read only the longhands used by the table importer. The inert document's
// winning values still go through the same validation as inline formatting.
const textProperties = [
  "background-color",
  "color",
  "font-size",
  "font-weight",
  "text-align",
  "vertical-align",
  "text-decoration-line",
];
const cellProperties = [...borderProperties, ...textProperties];
type Declaration = { order: number; value: string; important: boolean };

function wins(next: Declaration, previous: Declaration) {
  return next.important !== previous.important ? next.important : next.order > previous.order;
}

export function tableRules(doc: Document) {
  const classes = new Map<string, Map<string, Declaration>>();
  if (typeof CSSStyleSheet === "undefined" || !CSSStyleSheet.prototype.replaceSync) return classes;
  let order = 0;
  for (const style of doc.querySelectorAll("style")) {
    if (!(style instanceof HTMLStyleElement)) continue;
    const type = style.type.trim().toLowerCase();
    // Import only unconditional screen styles. Draft HTML cannot depend on window size or theme.
    const media = style.media.trim();
    if (
      (type && type !== "text/css") ||
      (media && !media.split(",").some((branch) => /^(all|screen)$/i.test(branch.trim())))
    )
      continue;
    let sheet: CSSStyleSheet;
    try {
      sheet = new CSSStyleSheet();
      sheet.replaceSync(style.textContent ?? "");
    } catch {
      // Keep inline styles and other sheets even if this sheet cannot be parsed.
      continue;
    }
    for (const rule of sheet.cssRules) {
      if (!(rule instanceof CSSStyleRule)) continue;
      // Validate the whole list first. A comma inside :is(...) or an attribute
      // selector must never turn part of a complex selector into a global rule.
      const names = new Set<string>();
      for (const part of rule.selectorText.split(",")) {
        const name = part.trim();
        if (/^\.[\w-]+$/.test(name)) names.add(name);
        else if (/^t[dh]$/i.test(name)) names.add(name.toLowerCase());
        else {
          names.clear();
          break;
        }
      }
      if (!names.size) continue;
      // Read each longhand once per rule. All branches share its source order,
      // and each tag or class keeps at most one winner per supported property.
      for (const prop of cellProperties) {
        const value = rule.style.getPropertyValue(prop);
        if (!value || value.length > 80) continue;
        const next = {
          order,
          value,
          important: rule.style.getPropertyPriority(prop) === "important",
        };
        for (const name of names) {
          let declarations = classes.get(name);
          if (!declarations) {
            declarations = new Map();
            classes.set(name, declarations);
          }
          const previous = declarations.get(prop);
          if (!previous || wins(next, previous)) declarations.set(prop, next);
        }
      }
      order++;
    }
  }
  return classes;
}

export function mergeTableRules(el: HTMLElement, rules: ReturnType<typeof tableRules>) {
  const cell = el instanceof HTMLTableCellElement;
  const table = cell ? el.closest("table") : null;
  const mode = table?.getAttribute("rules")?.trim().toLowerCase();
  const grid =
    table &&
    (mode === "all" ||
      ((!mode || mode === "auto") &&
        /^0*[1-9]\d*$/.test(table.getAttribute("border")?.trim() ?? "")));
  if (!grid && !rules.size) return;
  const tag = rules.get(el.localName);
  const classes = Array.from(el.classList, (name) => rules.get(`.${name}`));
  for (const prop of cell ? cellProperties : textProperties) {
    const tagRule = tag?.get(prop);
    let classRule: Declaration | undefined;
    for (const match of classes) {
      const next = match?.get(prop);
      if (next && (!classRule || wins(next, classRule))) classRule = next;
    }
    const rule = tagRule?.important && !classRule?.important ? tagRule : (classRule ?? tagRule);
    const hint = grid && prop.startsWith("border-");
    if (!rule && !hint) continue;
    const inline = el.style.getPropertyValue(prop);
    if (rule && (!inline || (rule.important && !el.style.getPropertyPriority(prop)))) {
      el.style.setProperty(prop, rule.value);
    } else if (!inline && hint) {
      const value = prop.endsWith("-width") ? "1px" : prop.endsWith("-style") ? "solid" : "#999";
      el.style.setProperty(prop, value);
    }
  }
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
