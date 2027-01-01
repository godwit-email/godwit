import type { Descendant, SlateEditor, TElement, TText, Value } from "platejs";
import {
  borderCSS,
  borderStyle,
  cellColor,
  colorKey,
  columnLayout,
  columnWidth,
  mergeTableRules,
  tableRules,
} from "./table";

// Removed with their content: anything that can load a resource or run, and form controls.
const LOADERS =
  "img,picture,source,video,audio,iframe,frame,frameset,object,embed,link,style,script,svg,math,template,noscript,title,meta,base,textarea,select";
// Only the compose editor supports tables. Keep the signature editor's existing fallback.
const TABLE_TAGS = new Set(["TABLE", "TBODY", "THEAD", "TFOOT", "TR", "TD", "TH"]);
const validSpan = (value: unknown) => /^[1-9]\d{0,2}$/.test(String(value ?? ""));
// Blocks outside the format set: a leaf becomes a paragraph, a container is unwrapped.
const BLOCKISH = new Set(
  "DIV CENTER SECTION ARTICLE HEADER FOOTER MAIN NAV ASIDE ADDRESS FIGURE FIGCAPTION DL DT DD FORM FIELDSET DETAILS SUMMARY CAPTION TABLE TBODY THEAD TFOOT TR TD TH H1 H2 H3 H4 H5 H6 PRE".split(
    " ",
  ),
);
const BLOCK = new Set([...BLOCKISH, "P", "UL", "OL", "LI", "BLOCKQUOTE"]);

/** A signature image's source: the data: URL Go's SignaturePage gives (sniffed png, jpeg, gif, webp). */
export const IMAGE_SRC = /^data:image\/(png|jpeg|gif|webp);base64,[A-Za-z0-9+/=]+$/;

/** A draft image's source: cid: of an image added to the draft (Go's core inlineImage names it). */
export const CID_SRC = /^cid:img-[0-9a-f]{32}@godwit$/;

const keptImage = (el: Element) => {
  const src = el.getAttribute("src") ?? "";
  return el.tagName === "IMG" && (IMAGE_SRC.test(src) || CID_SRC.test(src));
};

const SAFE_CSS_VALUE = /^([a-z0-9#%.,/\s'"\-+_]|rgba?\([0-9.,\s%]*\))+$/i;

// A size in the toolbar's range (9–36 pt); a pasted font-size:0 (hidden text) or 200px is dropped.
function inSizeRange(v: string): boolean {
  const m = /^(\d+(?:\.\d+)?)(px|pt)$/.exec(v);
  if (!m) return false;
  const pt = m[2] === "px" ? Number(m[1]) * 0.75 : Number(m[1]);
  return pt >= 9 && pt <= 36;
}

// Read only these properties, both from the inert document and from a Slate
// fragment. Fragments go through toHTML before they reach sanitize.
export function cellStyle(value: unknown): Record<string, string> {
  const style: Record<string, string> = {};
  if (!value || typeof value !== "object") return style;
  const { backgroundColor, color, fontSize, fontWeight, textAlign, verticalAlign } =
    value as Record<string, unknown>;
  if (cellColor(backgroundColor)) style.backgroundColor = backgroundColor;
  if (cellColor(color)) style.color = color;
  if (typeof fontSize === "string" && inSizeRange(fontSize)) style.fontSize = fontSize;
  if (typeof fontWeight === "string" && /^(normal|bold|[1-9]00)$/.test(fontWeight))
    style.fontWeight = fontWeight;
  if (typeof textAlign === "string" && /^(left|center|right|justify|start|end)$/.test(textAlign))
    style.textAlign = textAlign;
  if (typeof verticalAlign === "string" && /^(middle|bottom|baseline)$/.test(verticalAlign))
    style.verticalAlign = verticalAlign;
  return { ...style, ...borderStyle(value) };
}

function cellCSS(style: Record<string, string>) {
  const properties = Object.entries(style)
    .filter(([key]) => !key.startsWith("border"))
    .map(([key, v]) => `${key.replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`)}: ${v}`);
  return [borderCSS(style), "padding: 4px 8px", ...properties].join("; ");
}

// On the color property currentColor, like unset, takes the parent's color.
// An explicit initial instead resets to the default ink of a light document.
function foreground(el: HTMLElement) {
  const value = el.style.color || el.getAttribute("color") || "";
  if (/^(inherit|currentcolor|unset)$/i.test(value)) return "";
  return /^initial$/i.test(value) ? "black" : value;
}

function background(el: HTMLElement, color: string) {
  const value = el.style.backgroundColor || el.getAttribute("bgcolor") || "";
  if (/^(transparent|inherit|initial|unset)$/i.test(value) || /^rgba\([^)]+,\s*0\)$/.test(value))
    return "";
  return /^currentcolor$/i.test(value) ? color : value;
}

// Only opaque ink enters the model. Composite CSSOM's translucent rgb colors
// on the retained backdrop rather than losing light text on dark fills.
function opaqueInk(value: string, backdrop: string) {
  if (cellColor(value)) return value;
  const rgba = /^rgba\((\d{1,3}), ?(\d{1,3}), ?(\d{1,3}), ?(0?\.\d+)\)$/.exec(value);
  if (!rgba || !Number(rgba[4])) return "";
  const alpha = Number(rgba[4]);
  const bg = colorKey(backdrop);
  const rgb = rgba.slice(1, 4).map((v, i) => {
    const behind = Number.parseInt(bg.slice(i * 2, i * 2 + 2), 16);
    return Math.round(Math.min(255, Number(v)) * alpha + behind * (1 - alpha));
  });
  return `rgb(${rgb.join(", ")})`;
}

function underlined(el: HTMLElement) {
  return el.style.textDecorationLine.split(/\s+/).includes("underline");
}

function importCellText(cell: HTMLElement) {
  const ancestors: HTMLElement[] = [];
  for (let el: HTMLElement | null = cell; el; el = el.parentElement) {
    ancestors.push(el);
    if (el.tagName === "TABLE") break;
  }
  // Keep inherited type and alignment on the cell. Its descendants retain
  // their own runs, and the cellStyle allowlist validates the resolved values.
  for (const key of ["fontSize", "fontWeight", "textAlign"] as const) {
    for (const el of ancestors) {
      const value = el.style[key];
      if (!value || value === "inherit" || value === "unset") continue;
      if (el !== cell) cell.style[key] = value;
      break;
    }
  }
  let fg = "";
  let bg = "";
  for (const el of ancestors.reverse()) {
    fg = foreground(el) || fg;
    bg = background(el, fg) || bg;
  }
  const same = (a: string, b: string) => colorKey(a) === colorKey(b);
  const backdrop = cellColor(bg) ? bg : "white";
  let ink = opaqueInk(fg, backdrop);
  if (!cellColor(bg) && same(ink, backdrop)) ink = "";
  if (!ink && same(backdrop, "black")) ink = "white";
  cell.style.color = ink;
  cell.style.backgroundColor = cellColor(bg) ? bg : "";
  cell.removeAttribute("color");
  cell.removeAttribute("bgcolor");

  function visit(
    node: Node,
    sourceColor: string,
    sourceBackground: string,
    marked: boolean,
    underline: boolean,
  ) {
    if (node instanceof HTMLElement) {
      if (node.tagName === "TABLE") return;
      const color = foreground(node);
      const behind = background(node, color || sourceColor);
      if (node.style.color || node.hasAttribute("color")) {
        node.style.removeProperty("color");
        node.removeAttribute("color");
      }
      // Decorations propagate across inline descendants, even those with
      // text-decoration:none. Only the originating element can cancel its line.
      const line = underline || underlined(node);
      for (const child of [...node.childNodes]) {
        visit(child, color || sourceColor, behind || sourceBackground, marked || !!color, line);
      }
      return;
    }
    if (node.nodeType !== Node.TEXT_NODE || !node.textContent?.trim()) return;
    // Use the existing editable mark, never a synthetic link or a cell-wide
    // style that cannot be toggled off for an individual run.
    if (underline) {
      const u = cell.ownerDocument.createElement("u");
      node.parentNode?.replaceChild(u, node);
      u.append(node);
    }
    const inherited = ink || "black";
    const explicit = marked && opaqueInk(sourceColor, backdrop);
    let color = explicit || inherited;
    // Repair text that only became invisible after stripping an unsupported paint or fragment fill.
    // Exact equality leaves intentionally low-contrast, but distinct, source colors intact.
    if (
      same(color, backdrop) &&
      (!sourceColor || !sourceBackground || !same(sourceColor, sourceBackground))
    ) {
      color = same(inherited, backdrop) ? (same(backdrop, "black") ? "white" : "black") : inherited;
    }
    if (same(color, inherited) && color !== explicit) return;
    const span = cell.ownerDocument.createElement("span");
    span.style.color = color;
    node.parentNode?.replaceChild(span, node);
    span.append(node);
  }
  const line = underlined(cell);
  for (const child of [...cell.childNodes]) visit(child, fg, bg, false, line);
}

/**
 * Parses html on an inert DOMParser document (no script runs, nothing loads) and returns its body
 * with loaders removed and only links, safe font styles and cell formatting kept.
 * With images (an editor's load), an <img> whose src is IMAGE_SRC or CID_SRC stays, with its src only.
 */
export function sanitize(html: string, images = false, tables = true): HTMLElement {
  const body = new DOMParser().parseFromString(html, "text/html").body;
  const cells = tables ? body.querySelectorAll<HTMLTableCellElement>("td,th") : [];
  const rules = cells.length ? tableRules(body.ownerDocument) : undefined;
  for (const el of body.querySelectorAll(LOADERS)) if (!(images && keptImage(el))) el.remove();
  if (rules) {
    // Resolve class and tag rules before the first color walk. Rows can
    // supply inherited ink and a run can override it within the same cell.
    if (rules.size) {
      for (const el of body.querySelectorAll("table[class],table [class]")) {
        if (!(el instanceof HTMLElement) || el instanceof HTMLTableCellElement) continue;
        if (TABLE_TAGS.has(el.tagName) || el.closest("td,th")) mergeTableRules(el, rules);
      }
    }
    for (const cell of cells) {
      mergeTableRules(cell, rules);
      importCellText(cell);
    }
  }
  for (const el of [...body.querySelectorAll("*")].reverse()) {
    const cell = tables && (el.tagName === "TD" || el.tagName === "TH");
    const col = tables && el.tagName === "COL";
    const mode = el.getAttribute("rules")?.trim().toLowerCase();
    const borderless =
      tables &&
      el.tagName === "TABLE" &&
      mode !== "all" &&
      (el.getAttribute("border")?.trim() === "0" || mode === "none");
    const width =
      (cell || col) && el instanceof HTMLElement
        ? columnWidth(el.style.width || el.getAttribute("width") || "")
        : undefined;
    const cellText =
      tables && (el.tagName === "FONT" || el.tagName === "SPAN") && el.closest("td,th");
    for (const a of [...el.attributes]) {
      if (col && a.name === "span" && validSpan(a.value)) continue;
      if (cell && (a.name === "rowspan" || a.name === "colspan") && validSpan(a.value)) continue;
      if (a.name === "style" && el instanceof HTMLElement) {
        const fs = el.style.fontSize;
        const ff = el.style.fontFamily;
        const styles = cell || cellText ? cellStyle(el.style) : {};
        el.removeAttribute("style");
        if (cell) Object.assign(el.style, styles);
        if (cellText && styles.color) el.style.color = styles.color;
        if (cellText && styles.fontWeight) el.style.fontWeight = styles.fontWeight;
        if (inSizeRange(fs)) el.style.fontSize = fs;
        if (ff && SAFE_CSS_VALUE.test(ff)) el.style.fontFamily = ff;
        if (!el.getAttribute("style")) el.removeAttribute("style");
      } else if (
        !((el.tagName === "A" && a.name === "href") || (el.tagName === "IMG" && a.name === "src"))
      ) {
        el.removeAttribute(a.name);
      }
    }
    if (width) el.setAttribute("width", String(width));
    if (tables && el instanceof HTMLTableElement) {
      const cells = Array.from(el.rows).flatMap((row) => Array.from(row.cells));
      // Keep the default grid only for tables without any border information.
      if (borderless || cells.some((c) => c.style.borderTopStyle)) {
        for (const c of cells) if (!c.style.borderTopStyle) c.style.border = "none";
      }
    }
    if (tables && TABLE_TAGS.has(el.tagName)) {
      if (cell && ![...el.children].some((c) => BLOCK.has(c.tagName))) {
        const p = el.ownerDocument.createElement("p");
        p.append(...el.childNodes);
        if (!p.hasChildNodes()) p.append(el.ownerDocument.createElement("br"));
        el.append(p);
      }
      continue;
    }
    if (!BLOCKISH.has(el.tagName)) continue;
    if ([...el.children].some((c) => BLOCK.has(c.tagName))) {
      el.replaceWith(...el.childNodes);
    } else {
      const p = el.ownerDocument.createElement("p");
      p.append(...el.childNodes);
      el.replaceWith(p);
    }
  }
  return body;
}

const isText = (n: Descendant): n is TText => "text" in n;

function lastText(n: TElement): TText | undefined {
  const last = n.children.at(-1);
  if (!last) return undefined;
  return isText(last) ? last : last.type === "a" ? lastText(last) : undefined;
}

// A block's last <br> alone does not render a line (richtext.FromComposeHTML drops it too).
function dropTrailingBreak(nodes: Descendant[]) {
  for (const n of nodes) {
    if (isText(n)) continue;
    if (n.children.some((c) => isText(c) || c.type === "a")) {
      const t = lastText(n);
      if (t?.text.endsWith("\n")) t.text = t.text.slice(0, -1);
    } else {
      dropTrailingBreak(n.children);
    }
  }
}

/** Plate's HTML deserializer on sanitize(html, images); also the paste path. Not normalized. */
export function deserialize(editor: SlateEditor, html: string, images = false): Descendant[] {
  const nodes = editor.api.html.deserialize({
    element: sanitize(html, images, !!editor.plugins.table),
  }) as Descendant[];
  dropTrailingBreak(nodes);
  return nodes;
}

/**
 * Loads html into editor (normalized, outside undo history) and returns the editor's value; with
 * images, its IMAGE_SRC or CID_SRC images too (the editor's "img" plugin takes the ones it shows).
 */
export function fromHTML(editor: SlateEditor, html: string, images = false): Value {
  const nodes = deserialize(editor, html, images);
  editor.children = (nodes.length ? nodes : [{ type: "p", children: [{ text: "" }] }]) as Value;
  editor.tf.withoutSaving(() => editor.tf.normalize({ force: true }));
  return editor.children;
}

/**
 * The normalised URL if it is http(s)://host… or mailto:target, else null — the forms the native
 * editor.SetLink accepts.
 */
export function safeHref(url: string): string | null {
  const s = url.trim();
  if (!/^(https?:\/\/|mailto:)/i.test(s)) return null;
  try {
    const u = new URL(s);
    if (u.protocol === "mailto:" ? u.pathname.trim() !== "" : u.hostname !== "") return u.href;
  } catch {}
  return null;
}

const esc = (s: string) =>
  s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

// Spreadsheet programs may supply only TSV. Do not treat a single tab in
// prose as a table. Quoted cells may contain line breaks, tabs or doubled quotes.
export function spreadsheet(text: string, explicit: boolean): string | undefined {
  if (!text.includes("\t")) return;
  const rows: string[][] = [];
  let row: string[] = [];
  let field = "";
  let quoted = false;
  const input = text.replace(/\r\n?/g, "\n").replace(/\n$/, "");
  for (let i = 0; i <= input.length; i++) {
    const ch = input[i] ?? "\n";
    if (quoted) {
      if (ch !== '"') field += ch;
      else if (input[i + 1] === '"') {
        field += '"';
        i++;
      } else quoted = false;
    } else if (ch === '"' && !field) quoted = true;
    else if (ch === "\t" || ch === "\n") {
      row.push(field);
      field = "";
      if (ch === "\n") {
        if (row.length < 2 || (rows.length && row.length !== rows[0].length)) return;
        rows.push(row);
        row = [];
      }
    } else field += ch;
  }
  if (quoted || rows.length < (explicit ? 1 : 2)) return;
  return `<table>${rows.map((r) => `<tr>${r.map((v) => `<td>${esc(v).replace(/\n/g, "<br>")}</td>`).join("")}</tr>`).join("")}</table>`;
}

const isInline = (n: Descendant) => isText(n) || n.type === "a";
const textOf = (n: Descendant): string => (isText(n) ? n.text : n.children.map(textOf).join(""));

// A bare link uses the recipient's link color even when the cell sets its own.
// Write the cell ink on otherwise unmarked link text, including links made after paste.
function inline(n: Descendant, cellInk?: string, linked = false): string {
  if (isText(n)) {
    let s = esc(n.text).replace(/\n/g, "<br>");
    if (n.strikethrough) s = `<s>${s}</s>`;
    if (n.underline) s = `<u>${s}</u>`;
    if (n.italic) s = `<em>${s}</em>`;
    if (n.bold) s = `<strong>${s}</strong>`;
    const style: string[] = [];
    const ink = cellColor(n.cellColor) ? n.cellColor : linked && n.text && cellInk;
    if (ink) style.push(`color: ${ink}`);
    if (typeof n.fontSize === "string" && SAFE_CSS_VALUE.test(n.fontSize)) {
      style.push(`font-size: ${esc(n.fontSize)}`);
    }
    if (typeof n.fontFamily === "string" && SAFE_CSS_VALUE.test(n.fontFamily)) {
      style.push(`font-family: ${esc(n.fontFamily)}`);
    }
    if (style.length > 0) {
      s = `<span style="${style.join("; ")}">${s}</span>`;
    }
    return s;
  }
  const href = n.type === "a" ? safeHref(String(n.url ?? "")) : null;
  const kids = n.children.map((child) => inline(child, cellInk, !!href)).join("");
  return href ? `<a href="${esc(href)}">${kids}</a>` : kids;
}

// A paragraph of inline nodes. As richtext.ToHTML: an empty one holds a <br>, and a trailing
// break needs a second one.
function para(children: Descendant[], cellInk?: string): string {
  let body = children.map((n) => inline(n, cellInk)).join("");
  if (body === "" || lastText({ type: "p", children })?.text.endsWith("\n")) body += "<br>";
  return `<p>${body}</p>`;
}

const blocks = (children: Descendant[], cellInk?: string) =>
  children.map((n) => block(n, cellInk)).join("");

function item(n: Descendant, cellInk?: string): string {
  if (isText(n) || n.type !== "li") return `<li>${block(n, cellInk)}</li>`;
  return `<li>${n.children.every(isInline) ? para(n.children, cellInk) : blocks(n.children, cellInk)}</li>`;
}

// Writes only the format set (and the signature's or the draft's images); any other node (or one out of place)
// becomes a paragraph of its text, or nothing when it has none (a rule).
function block(n: Descendant, cellInk?: string): string {
  if (isText(n)) return para([n]);
  const inlineOnly = n.children.every(isInline);
  switch (n.type) {
    case "table": {
      const layout = columnLayout(n.colSizes);
      const size = layout
        ? `; table-layout: fixed; width: ${layout.width}px; word-break: break-word`
        : "";
      const cols = layout
        ? `<colgroup>${layout.widths.map((px) => `<col width="${px}" style="width: ${px}px">`).join("")}</colgroup>`
        : "";
      return `<table border="0" cellpadding="4" cellspacing="0" style="border-collapse: collapse${size}">${cols}<tbody>${blocks(n.children)}</tbody></table>`;
    }
    case "tr":
      return `<tr>${blocks(n.children)}</tr>`;
    case "td":
    case "th": {
      const attrs = n.attributes as Record<string, unknown> | undefined;
      const span = (key: string) => {
        const v = attrs?.[key];
        return validSpan(v) && Number(v) > 1 ? ` ${key}="${Number(v)}"` : "";
      };
      const style: Record<string, string> = { verticalAlign: "top", ...cellStyle(n.cellStyle) };
      const ink = style.color ?? (style.backgroundColor ? "black" : undefined);
      const body = inlineOnly ? para(n.children, ink) : blocks(n.children, ink);
      return `<${n.type}${span("colspan")}${span("rowspan")} style="${cellCSS(style)}">${body}</${n.type}>`;
    }
    case "img": {
      const src = String(n.url ?? "");
      return IMAGE_SRC.test(src) || CID_SRC.test(src) ? `<img src="${src}">` : "";
    }
    case "p":
    case "lic":
      if (inlineOnly) return para(n.children, cellInk);
      break;
    case "blockquote":
      return `<blockquote>${inlineOnly ? para(n.children, cellInk) : blocks(n.children, cellInk)}</blockquote>`;
    case "ul":
    case "ol":
      return `<${n.type}>${n.children.map((child) => item(child, cellInk)).join("")}</${n.type}>`;
  }
  const text = textOf(n);
  return text ? para([{ text }]) : "";
}

/** Serializes the editor's value to the format set's HTML; text escaped, soft breaks as <br>. */
export function toHTML(value: Value): string {
  return blocks(value);
}

// A line of the plain text: a block of inline nodes (a paragraph, a list item's text).
const isLine = (n: Descendant) => isText(n) || n.children.every(isInline);
// An image block is no line: webui's plainText reads no text in an <img>.
const isImage = (n: Descendant) => !isText(n) && n.type === "img";

/**
 * The value's plain text, the ⌘K contract webui's plainText keeps: blocks joined by "\n", a soft
 * break "\n" (the trailing one fromHTML already dropped), entities decoded; UTF-16 like JS strings.
 */
export function toText(value: Value): string {
  const lines = (ns: Descendant[]): string[] =>
    ns.flatMap((n) =>
      isImage(n) ? [] : isLine(n) ? [textOf(n)] : lines((n as TElement).children),
    );
  return lines(value).join("\n");
}

/** Where point (a text node's path and offset) falls in toText(value), in UTF-16 code units. */
export function offsetOf(value: Value, point: { path: number[]; offset: number }): number {
  let pos = 0;
  let lines = 0;
  const same = (p: number[]) =>
    p.length === point.path.length && p.every((x, i) => x === point.path[i]);
  const walk = (ns: Descendant[], path: number[], line: boolean): number | undefined => {
    for (const [i, n] of ns.entries()) {
      const at = [...path, i];
      if (isImage(n)) {
        // A point on the image (its void text) falls where the text is: before the next line.
        if (at.every((x, j) => x === point.path[j])) return pos;
        continue;
      }
      if (!line && isLine(n) && lines++ > 0) pos++; // the "\n" before a line
      if (isText(n)) {
        if (same(at)) return pos + point.offset;
        pos += n.text.length;
        continue;
      }
      const r = walk(n.children, at, line || isLine(n));
      if (r !== undefined) return r;
    }
    return undefined;
  };
  return walk(value, [], false) ?? pos;
}
