import { upsertLink } from "@platejs/link";
import type { Descendant, Path, TText, Value } from "platejs";
import { createPlateEditor } from "platejs/react";
// The ⌘K contract's cases, shared with webui's plainText (Go).
import shared from "../../../../webui/testdata/selection.json?raw";
import tableLink from "../../../../webui/testdata/table-link.html?raw";
import tencentDraft from "../../../../webui/testdata/tencent-docs-draft.html?raw";
import tencentPaste from "../../../../webui/testdata/tencent-docs-paste.html?raw";
import wpsDraft from "../../../../webui/testdata/wps-draft.html?raw";
import wpsPaste from "../../../../webui/testdata/wps-paste.html?raw";
import { fromHTML, offsetOf, safeHref, sanitize, toHTML, toText } from "./html";
import { plugins, SafePastePlugin } from "./plugins";
import { tableRules } from "./table";

const editor = () => createPlateEditor({ plugins });
const round = (s: string) => toHTML(fromHTML(editor(), s));
const singleCell =
  '<table border="0" cellpadding="4" cellspacing="0" style="border-collapse: collapse"><tbody><tr><td style="border: 1px solid #999; padding: 4px 8px; vertical-align: top"><p>c</p></td></tr></tbody></table>';

describe("html", () => {
  it("round-trips the allowed formats", () => {
    for (const s of [
      "<p>a</p>",
      "<p><strong>b</strong> <em>i</em></p>",
      '<p><a href="https://x.com/">l</a></p>',
      "<ul><li><p>1</p></li></ul>",
      "<ol><li><p>1</p></li><li><p>2</p></li></ol>",
      "<blockquote><p>q</p></blockquote>",
      '<p><u>u</u> <s>s</s> <span style="font-size: 20px">fs</span> <span style="font-family: Georgia">ff</span></p>',
      "<p>a<br>b</p>",
      // A trailing soft break is written as richtext.ToHTML writes it: a last <br> alone does not render.
      "<p>a<br><br></p>",
      // An empty paragraph holds a <br>, as richtext.ToHTML writes it; FromComposeHTML drops <p></p>.
      "<p><br></p><p>x</p>",
      "<ul><li><p>1</p><ul><li><p>1.1</p></li></ul></li></ul>",
      "<p>&lt;a&gt; &amp; b</p>",
    ]) {
      expect(round(s)).toBe(s);
    }
  });

  it("keeps data: images only when asked (the signature editor's load), never on paste", () => {
    const png = "data:image/png;base64,iVBORw0KGgo=";
    const src = `<p>a</p><img src="${png}" onerror="x()"><img src="https://t.example/p"><img src="data:image/svg+xml;base64,PHN2Zz4=">`;
    const kept = [...sanitize(src, true).querySelectorAll("img")];
    expect(kept.map((i) => i.outerHTML)).toEqual([`<img src="${png}">`]);
    expect(sanitize(src).querySelectorAll("img")).toHaveLength(0);
  });

  it("keeps a draft's cid: image on load and save, never on paste", () => {
    const img = `<img src="cid:img-${"0".repeat(32)}@godwit">`;
    const src = `<p>a</p>${img}<img src="cid:sig-${"0".repeat(32)}@godwit"><img src="data:image/png;base64,iVBORw0KGgo="><p>b</p>`;
    expect(toHTML(fromHTML(editor(), src, true))).toBe(`<p>a</p>${img}<p>b</p>`);
    expect(round(src)).toBe("<p>a</p><p>b</p>");
  });

  it("reads the native page's richtext.ToHTML output, line breaks kept", () => {
    // From internal/richtext TestToHTMLRoundTrip's source, as ToHTML writes it (plus a trailing break).
    const native =
      '<p>Hi <b>bold </b><b><i>both</i></b> <a href="https://x.example/?a=1&amp;b=2">link &lt;3</a></p><p><br></p><p>a<br>b</p><ul><li>one<ul><li>sub</li></ul></li><li>two</li></ul><ol><li>first</li></ol><blockquote><p>q1</p><blockquote><p>q2</p></blockquote><p>q1b</p></blockquote><p>end 中文</p><p>tail<br><br></p>';
    expect(round(native)).toBe(
      '<p>Hi <strong>bold </strong><strong><em>both</em></strong> <a href="https://x.example/?a=1&amp;b=2">link &lt;3</a></p><p><br></p><p>a<br>b</p><ul><li><p>one</p><ul><li><p>sub</p></li></ul></li><li><p>two</p></li></ul><ol><li><p>first</p></li></ol><blockquote><p>q1</p><blockquote><p>q2</p></blockquote><p>q1b</p></blockquote><p>end 中文</p><p>tail<br><br></p>',
    );
  });

  it("empty input is one empty paragraph", () => {
    expect(fromHTML(editor(), "")).toEqual([{ type: "p", children: [{ text: "" }] }]);
    expect(fromHTML(editor(), "  ")).toEqual([{ type: "p", children: [{ text: "" }] }]);
  });

  it("paste keeps only allowed formats", () => {
    const out = round(
      '<h1 style="color:red">T</h1><table><tr><td>c</td></tr></table><img src="https://t/x.png"><p><u>u</u><s>s</s><span style="font-size:30px">sz</span><span style="color:blue">drop</span><span style="font-size:0px">h</span><span style="font-size:200px">L</span></p>',
    );
    expect(out).toBe(
      `<p>T</p>${singleCell}<p><u>u</u><s>s</s><span style="font-size: 30px">sz</span>drophL</p>`,
    );
  });

  it("pasted plain text takes the caret's marks, a toggled-off one included", () => {
    const e = editor();
    fromHTML(e, "<p><strong>b</strong></p>");
    e.tf.select(e.api.end([]));
    const paste = () =>
      e.tf.insertData({
        getData: (type: string) => (type === "text/plain" ? "x\ny" : ""),
        files: [],
        types: ["text/plain"],
      } as unknown as DataTransfer);
    paste();
    expect(toHTML(e.children)).toBe("<p><strong>bx</strong></p><p><strong>y</strong></p>");
    e.tf.toggleMark("bold");
    paste();
    expect(toHTML(e.children)).toBe("<p><strong>bx</strong></p><p><strong>y</strong>x</p><p>y</p>");
  });

  it("pasting HTML into the editor takes the same path", () => {
    const e = editor();
    fromHTML(e, "<p>x</p>");
    e.tf.select(e.api.end([]));
    const html = '<h1>T</h1><table><tr><td>c</td></tr></table><img src="https://t/x.png">';
    e.tf.insertData({
      getData: (type: string) => (type === "text/html" ? html : ""),
      files: [],
      types: ["text/html"],
    } as unknown as DataTransfer);
    expect(toHTML(e.children)).toBe(`<p>xT</p>${singleCell}<p><br></p>`);
  });

  it("deserialize runs no script and strips loaders", async () => {
    const w = window as unknown as { __hit?: number };
    const html =
      '<img src=x onerror="window.__hit=1"><script>window.__hit=2</script><iframe src=x></iframe><p style="background:url(x)">t</p>';
    const body = sanitize(html);
    expect(body.querySelector("img, iframe, script")).toBeNull();
    expect(body.querySelector("[src], [style], [onerror]")).toBeNull();
    expect(toHTML(fromHTML(editor(), html))).toBe("<p>t</p>");
    await new Promise((r) => setTimeout(r, 10));
    expect(w.__hit).toBeUndefined();
  });

  it("unsafe links dropped", () => {
    expect(round('<p><a href="javascript:alert(1)">x</a></p>')).toBe("<p>x</p>");
    expect(round('<p><a href="/rel">x</a><a href="#f">y</a></p>')).toBe("<p>xy</p>");
    expect(safeHref("ftp://x")).toBeNull();
    expect(safeHref("https://")).toBeNull();
    expect(safeHref("javascript:alert(1)")).toBeNull();
    expect(safeHref("mailto:a@b.c")).toBe("mailto:a@b.c");
    expect(safeHref("https://x.com/a")).toBe("https://x.com/a");
  });

  it("safeHref returns the normalised URL, only in the forms Go's SetLink accepts", () => {
    for (const bad of [
      "https:example.com",
      "https:/example.com",
      "mailto:",
      "mailto:  ",
      "java\tscript:alert(1)",
      "//x.com",
      "x.com",
      "",
    ]) {
      expect(safeHref(bad), bad).toBeNull();
    }
    expect(safeHref("  https://x.com  ")).toBe("https://x.com/");
    expect(safeHref("HTTPS://X.com/A")).toBe("https://x.com/A");
    expect(safeHref("MAILTO:a@b.c")).toBe("mailto:a@b.c");
    expect(round('<p><a href="https:example.com">x</a></p>')).toBe("<p>x</p>");
  });

  it("the serializer degrades nodes outside the format set to paragraphs", () => {
    const li = { type: "li", children: [{ type: "lic", children: [{ text: "t" }] }] };
    expect(toHTML([{ type: "taskList", children: [li] }])).toBe("<p>t</p>");
    expect(toHTML([li])).toBe("<p>t</p>");
    expect(toHTML([{ type: "h1", children: [{ text: "H", bold: true }] }])).toBe("<p>H</p>");
    expect(toHTML([{ type: "ul", children: [{ type: "p", children: [{ text: "x" }] }] }])).toBe(
      "<ul><li><p>x</p></li></ul>",
    );
  });

  it("list-classic's task list is not registered", () => {
    expect(editor().plugins.taskList).toBeUndefined();
  });
});

function data(d: { html?: string; text?: string; fragment?: unknown }): DataTransfer {
  const m: Record<string, string> = {
    "text/html": d.html ?? "",
    "text/plain": d.text ?? "",
    "application/x-slate-fragment": d.fragment
      ? btoa(encodeURIComponent(JSON.stringify(d.fragment)))
      : "",
  };
  return {
    getData: (t: string) => m[t] ?? "",
    files: [],
    types: Object.keys(m).filter((k) => m[k]),
  } as unknown as DataTransfer;
}

describe("paste", () => {
  const paste = (d: Parameters<typeof data>[0], images: Record<string, string> = {}) => {
    const e = editor();
    e.setOption(SafePastePlugin, "images", images);
    fromHTML(e, "<p>x</p>");
    e.tf.select(e.api.end([]));
    // slate-react's onPaste/onDrop call the editor's legacy insertData, which Plate binds to tf.
    (e as unknown as { insertData(d: DataTransfer): void }).insertData(data(d));
    return toHTML(e.children);
  };

  it("HTML that sanitises to nothing inserts nothing, or the plain text", () => {
    expect(paste({ html: '<img src="https://t/x.png">' })).toBe("<p>x</p>");
    expect(paste({ html: "<script>1</script>", text: "a\nb" })).toBe("<p>xa</p><p>b</p>");
  });

  it("keeps the pasted header background", () => {
    const out = paste({
      html: '<table><tr><th style="background-color:#1769aa">进度</th></tr></table>',
    });
    expect(out).toContain("background-color: rgb(23, 105, 170)");
    expect(round(out)).toBe(out);
  });

  it.each([
    ['<tr style="color:white"><td style="background:black">Due</td></tr>', "white", "black"],
    ['<tr style="background:black"><td style="color:white">Due</td></tr>', "white", "black"],
    [
      '<thead style="background:#333"><tr><th style="color:white">Due</th></tr></thead>',
      "white",
      "rgb(51, 51, 51)",
    ],
    [
      '<tr style="color:white"><td style="background:#ffc000">Due</td></tr>',
      "white",
      "rgb(255, 192, 0)",
    ],
    [
      '<tr style="background:black;color:white"><td style="background:yellow;color:blue">Due</td></tr>',
      "blue",
      "yellow",
    ],
    ['<tr><td style="background:#ddd">Due</td></tr>', "", "rgb(221, 221, 221)"],
    ['<tr><td style="color:blue">Due</td></tr>', "blue", ""],
    ['<tr><td style="color:white;background:rgba(0,0,0,.9)">Due</td></tr>', "", ""],
  ])("preserves safe effective cell paint in %s", (rows, color, background) => {
    const out = paste({ html: `<table>${rows}</table>` });
    const cell = new DOMParser()
      .parseFromString(out, "text/html")
      .querySelector<HTMLTableCellElement>("td,th");
    expect(cell?.style.color).toBe(color);
    expect(cell?.style.backgroundColor).toBe(background);
    expect(round(out)).toBe(out);
  });

  it.each(["inherit", "currentColor", "unset"])(
    "resolves color: %s at cells and inside runs",
    (word) => {
      const out = paste({
        html: `<table style="background:#111;color:white"><tr style="color:${word}">
        <td style="color:${word};background:inherit">Cell</td>
        <td style="color:yellow"><span style="color:white">W<b style="color:${word}">Due</b><em style="color:lime">Y</em></span>Tail</td>
        </tr></table>`,
      });
      const [a, b] = new DOMParser().parseFromString(out, "text/html").querySelectorAll("td");
      expect(a.style.color).toBe("white");
      expect(a.style.backgroundColor).toBe("rgb(17, 17, 17)");
      expect(b.style.color).toBe("yellow");
      expect(b.innerHTML).toBe(
        '<p><span style="color: white">W</span><span style="color: white"><strong>Due</strong></span><span style="color: lime"><em>Y</em></span>Tail</p>',
      );
      expect(round(out)).toBe(out);
    },
  );

  it("flattens translucent ink against the retained fill without inheriting initial", () => {
    const out = paste({
      html: `<table><tr style="background:#101010"><td style="color:rgba(255,255,255,.9)">A</td>
      <td><span style="color:rgba(255,255,255,.9)"><b style="color:inherit">B</b></span></td>
      <td style="background:white;color:red"><span style="color:initial">C</span></td></tr></table>`,
    });
    const [a, b, c] = new DOMParser().parseFromString(out, "text/html").querySelectorAll("td");
    expect(a.style.color).toBe("rgb(231, 231, 231)");
    expect(b.querySelector("span")?.style.color).toBe(a.style.color);
    expect(c.querySelector("span")?.style.color).toBe("black");
    expect(out).not.toMatch(/rgba|initial|inherit/);
    expect(round(out)).toBe(out);
  });

  it("retains safe block and link paint and only repairs a fragment that loses its background", () => {
    const out = paste({
      html: `<table bgcolor="#000"><tr><td style="color:white">
      <div style="color:yellow">Heading</div><p><b style="color:#fff">Due</b>
      <a href="https://example.com" style="color:yellow">Link</a>
      <span style="color:black;background:white">Amount</span></p>
      </td></tr></table>`,
    });
    const doc = new DOMParser().parseFromString(out, "text/html");
    const cell = doc.querySelector("td");
    expect(cell?.style.backgroundColor).toBe("rgb(0, 0, 0)");
    expect(cell?.style.color).toBe("white");
    expect(cell?.querySelector("a span")?.getAttribute("style")).toBe("color: yellow");
    expect(cell?.querySelector("span > strong")?.textContent).toBe("Due");
    expect(out).toContain('<span style="color: yellow">Heading</span>');
    expect(out).not.toMatch(/color: black[^>]*>Amount/);
    expect(round(out)).toBe(out);
  });

  it("writes the repaired and inherited link colors into the message itself", () => {
    const out = paste({
      html: `<table><tr style="background:#0000ee;color:white">
        <td><a href="https://example.org/a?x=1&amp;y=2" style="background:white;color:#0000ee">repair</a></td>
        <td><blockquote><p><a href="mailto:a@b.c" style="color:inherit">inherited<em style="color:yellow">Y</em></a></p></blockquote></td>
        <td><a href="javascript:alert(1)">unsafe</a></td></tr></table>`,
    });
    expect(out).toContain(
      '<a href="https://example.org/a?x=1&amp;y=2"><span style="color: white">repair</span></a>',
    );
    expect(out).toContain(
      '<a href="mailto:a@b.c"><span style="color: white">inherited</span><span style="color: yellow"><em>Y</em></span></a>',
    );
    expect(out).not.toContain("javascript:");
    expect(round(out)).toBe(out);
  });

  it("also colors links the toolbar creates later, only inside painted cells", () => {
    const e = editor();
    const link = '<a href="https://example.com/">plain</a>';
    fromHTML(
      e,
      `<table><tr><td style="background:#0000ee;color:white">Budget</td><td>${link}</td></tr></table><p>${link}</p>`,
    );
    e.tf.select({ anchor: e.api.start([0, 0, 0]), focus: e.api.end([0, 0, 0]) });
    upsertLink(e, { url: "https://example.org/a?x=1&y=2" });
    const out = toHTML(e.children);
    // The same body goes through TestComposeTableSaveReloadSend.
    expect(out).toBe(tableLink.trim());
    expect(round(out)).toBe(out);
  });

  it("imports cell decorations as editable underline marks, not links or raw CSS", () => {
    const out = paste({
      html: `<p style="text-decoration:underline">Outside</p>
        <table><tr><td style="text-decoration:underline solid red">
        <p>A<span style="text-decoration-line:none">B</span></p><p><em>C</em></p></td>
        <td><span style="text-decoration-line:underline">D</span>E<font style="text-decoration-line:line-through">F</font></td>
        <td style="text-decoration-line:underline"></td></tr></table>`,
    });
    expect(out).toContain("<p>xOutside</p>");
    expect(out).toContain("<p><u>AB</u></p><p><em><u>C</u></em></p>");
    expect(out).toContain("<p><u>D</u>EF</p>");
    expect(out).not.toMatch(/<a |text-decoration|<u><br>/);
    expect(round(out)).toBe(out);
  });

  it("lets the author edit and remove part of a pasted cell underline", () => {
    const e = editor();
    fromHTML(e, "<p>x</p>");
    e.tf.select(e.api.end([]));
    e.tf.insertData(
      data({ html: '<table><tr><td style="text-decoration:underline">AB</td></tr></table>' }),
    );
    const start = e.api.start([1, 0, 0]);
    e.tf.select({ ...start, offset: 1 });
    e.tf.insertText("!");
    expect(toHTML(e.children)).toContain("<u>A!B</u>");
    e.tf.select({ anchor: start, focus: { ...start, offset: 2 } });
    e.tf.toggleMark("underline");
    const out = toHTML(e.children);
    expect(out).toContain("<p>A!<u>B</u></p>");
    expect(round(out)).toBe(out);
  });

  it("cascades cell styles per property before resolving row and run colors", () => {
    const out = paste({
      html: `<style>
        td,TH { color:red; font-size:10pt; font-weight:400; vertical-align:middle }
        .row { color:white; font-size:14pt; text-align:right }
        .a,.b { color:inherit; background:#111; font-weight:700; text-decoration:underline }
        .a { color:green; text-align:left; text-decoration-line:none }
        .b { color:currentColor; font-size:inherit; text-align:center!important }
        .blue { color:blue; text-decoration-line:underline }
      </style><table><tr class="row">
        <td class="b a" style="text-align:right">A</td>
        <th class="a b" style="text-align:left!important;color:yellow;font-size:11pt">B</th>
        <td class="a" style="color:inherit">C<span class="blue">D</span></td>
      </tr></table>`,
    });
    const cells = new DOMParser()
      .parseFromString(out, "text/html")
      .querySelectorAll<HTMLElement>("td,th");
    expect(
      Array.from(cells, ({ style: s }) => [
        s.color,
        s.backgroundColor,
        s.fontSize,
        s.fontWeight,
        s.textAlign,
        s.verticalAlign,
      ]),
    ).toEqual([
      ["white", "rgb(17, 17, 17)", "14pt", "700", "center", "middle"],
      ["yellow", "rgb(17, 17, 17)", "11pt", "700", "left", "middle"],
      ["white", "rgb(17, 17, 17)", "10pt", "700", "left", "middle"],
    ]);
    expect(cells[2].innerHTML).toBe('<p>C<span style="color: blue"><u>D</u></span></p>');
    expect(out.match(/<u>/g)).toHaveLength(1);
    expect(round(out)).toBe(out);
  });

  it("keeps table hints separate from the text cascade and limits rules to safe cell formatting", () => {
    const out = paste({
      html: `<style media="print">.x{color:red!important}</style>
        <style>.x{color:green; background-image:url(https://tracker.example); font-size:0;
        font-weight:900; text-align:var(--x); width:777px; position:fixed; display:none; text-decoration:underline}
        td { color:blue!important; text-decoration-line:none!important }
        table .bad,.x { background:orange!important }</style>
        <p class="x">Outside</p><table border="1"><tr><td class="x" style="color:white">A</td>
        <td class="x" style="text-decoration:underline!important;color:purple!important">B</td></tr></table>`,
    });
    expect(out).toContain("<p>xOutside</p>");
    expect(out.match(/border: 1px solid #999/g)).toHaveLength(2);
    expect(out).toContain("color: blue; font-weight: 900");
    expect(out).toContain("color: purple; font-weight: 900");
    expect(out).toContain("<p>A</p>");
    expect(out).toContain("<p><u>B</u></p>");
    expect(out).not.toMatch(
      /<a |tracker|url\(|fixed|display|font-size|text-align|background|var\(|777|class=/,
    );
    expect(round(out)).toBe(out);
  });

  it("bounds repeated sheet declarations and never applies them to the signature editor", () => {
    const css =
      ".a,.b{color:white;background:navy;font-size:12pt;font-weight:bold;text-align:right;vertical-align:middle;text-decoration:underline;border:1px solid red}";
    const html = `<style>${css.repeat(250)}.a{font-size:14pt}</style><table><tr><td class="a">A</td></tr></table>`;
    const rules = tableRules(new DOMParser().parseFromString(html, "text/html"));
    expect(rules.get(".a")?.size).toBe(19);
    expect(rules.get(".b")?.size).toBe(19);
    expect(rules.get(".a")?.get("font-size")?.value).toBe("14pt");
    expect(sanitize(html, false, false).innerHTML).toBe("<p>A</p>");
  });

  // Real, redacted HTML clipboard samples from #1185. Both have seven logical
  // columns but no unmerged row from which the editor could infer their widths.
  describe.each([
    {
      source: "腾讯文档在线版 Excel",
      html: tencentPaste,
      draft: tencentDraft,
      // The table says 0px, the title 2000px and a three-column cell 1418px.
      widths: [121, 201, 480, 103, 666, 120, 140],
      headingEdges: ["L", "RL", "TRBL", "L", "RBL"],
      dataRows: 5,
      multiline: true,
    },
    {
      source: "WPS 表格",
      html: wpsPaste,
      draft: wpsDraft,
      // 48pt, 170.8pt, four 48pt columns in one col, then 302.5pt.
      widths: [64, 228, 64, 64, 64, 64, 403],
      // td defaults to none. Rows 3–5 combine class edges with an inline right edge.
      headingEdges: ["L", "RL", "TRL", "RL", "RBL", "L", "RBL"],
      dataRows: 1,
      multiline: false,
    },
  ])("$source", ({ html, draft, widths, headingEdges, dataRows, multiline }) => {
    const header = headingEdges.length;
    const read = (out: string) => new DOMParser().parseFromString(out, "text/html").body;

    it("keeps the seven columns, spans, breaks, empty cells and individual edges on reload", () => {
      const out = paste({ html, text: "plain fallback" });
      expect(round(out)).toBe(out);
      const body = read(out);
      expect(body.querySelectorAll("table")).toHaveLength(1);
      const table = body.querySelectorAll("table")[0];
      expect(table.style.tableLayout).toBe("fixed");
      expect(table.style.width).toBe(`${widths.reduce((a, b) => a + b)}px`);
      expect(
        Array.from(table.querySelectorAll("col"), (col) => [col.width, col.style.width, col.span]),
      ).toEqual(widths.map((n) => [String(n), `${n}px`, 1]));
      expect(table.rows).toHaveLength(11);
      for (const [i, row] of Array.from(table.rows).entries()) {
        expect(Array.from(row.cells, (cell) => cell.colSpan)).toEqual(
          i < header ? [7] : [1, 1, 3, 2],
        );
        for (const cell of row.cells) {
          expect(cell.rowSpan).toBe(1);
          const edges = headingEdges[i] ?? "TRBL";
          for (const side of ["Top", "Right", "Bottom", "Left"] as const) {
            const key = `border${side}` as const;
            if (edges.includes(side[0])) {
              expect(cell.style[key]).toBe("0.5pt solid rgb(0, 0, 0)");
            } else {
              expect(cell.style[`${key}Style`]).toBe("none");
            }
          }
          const blank = i === header - 2 || i > header + dataRows;
          const lines = multiline && i === 2 ? 5 : 1;
          expect(cell.textContent).toBe(blank ? "" : "示例".repeat(lines));
          if (lines === 5)
            expect(cell.innerHTML).toBe("<p>示例<br>示例<br>示例<br>示例<br>示例</p>");
        }
      }
    });

    it("keeps red and grey headings and blue underlined text without creating links", () => {
      const out = paste({ html });
      // The Go save/reopen/MIME test uses the expected stored body. Only the
      // spelling of void tags (<br/>, <col .../>) differs from the editor.
      const expected = draft.trim().replaceAll("/>", ">");
      expect(round(draft.trim())).toBe(expected);
      const body = read(out);
      expect(body.querySelector("a")).toBeNull();
      const rows = body.querySelectorAll("tr");
      const paint = (cell: HTMLTableCellElement) => [cell.style.backgroundColor, cell.style.color];
      for (const i of [1, header - 1]) {
        expect.soft(paint(rows[i].cells[0])).toEqual(["rgb(192, 0, 0)", "rgb(255, 255, 255)"]);
      }
      expect
        .soft(Array.from(rows[header].cells, paint))
        .toEqual(Array(4).fill(["rgb(217, 217, 217)", "rgb(0, 0, 0)"]));
      const heading = rows[header].cells[0].style;
      expect
        .soft([heading.fontSize, heading.textAlign, heading.verticalAlign])
        .toEqual(["10pt", "center", "middle"]);
      const blue = Array.from(rows)
        .slice(header + 1, header + 1 + dataRows)
        .map((row) => row.cells[1]);
      for (const cell of blue) {
        expect.soft((cell.querySelector("span") ?? cell).style.color).toBe("rgb(23, 92, 235)");
      }
      expect(blue.map((cell) => cell.querySelector("u")?.textContent)).toEqual(
        Array(dataRows).fill("示例"),
      );
      expect(out).toBe(expected);
    });
  });

  it("preserves Tencent Docs styled merged cells and inline font colors", () => {
    const html = `<table><tr><td colspan="7" style="background-color:rgb(192,0,0);color:rgb(255,255,255);font-size:12pt;font-weight:bold;text-align:left;vertical-align:middle;width:2000px">Title</td></tr>
      <tr><td style="background:#d9d9d9;color:black;text-align:center">Header</td><td colspan="6"><font style="color:rgb(255,0,0);font-weight:bold">Note</font></td></tr></table>`;
    const out = paste({ html });
    expect(out).toContain('colspan="7"');
    expect(out).toContain("background-color: rgb(192, 0, 0)");
    expect(out).toContain("color: rgb(255, 255, 255)");
    expect(out).toContain("font-size: 12pt");
    expect(out).toContain("font-weight: bold");
    expect(out).toContain("vertical-align: middle");
    expect(out).toContain("text-align: left");
    expect(out).toContain("text-align: center");
    expect(out).toContain("background-color: rgb(217, 217, 217)");
    expect(out).toContain('<span style="color: rgb(255, 0, 0)"><strong>Note</strong></span>');
    expect(out).not.toContain("2000px");
    expect(round(out)).toBe(out);
  });

  it("drops unsafe, invisible and layout styles from HTML and clipboard fragments", () => {
    const html =
      '<table><tr><td style="color:transparent;position:fixed;background-image:url(https://tracker.example);text-align:var(--x);font-size:0"><span style="color:var(--x)">ok</span></td></tr></table>';
    expect(paste({ html })).not.toMatch(/tracker|url\(|fixed|transparent|var\(|font-size/);
    const cellStyle = {
      color: 'red" onclick="x',
      backgroundColor: "url(https://tracker.example)",
      fontSize: "0px",
      textAlign: ["left"],
      verticalAlign: "top;display:none",
    };
    const td = { type: "td", cellStyle, children: [{ text: "ok", cellColor: cellStyle.color }] };
    const table = { type: "table", children: [{ type: "tr", children: [td] }] };
    expect(toHTML([table])).not.toMatch(/onclick|url\(|tracker|display|font-size|text-align/);
    expect(paste({ fragment: [table] })).not.toMatch(
      /onclick|url\(|tracker|display|font-size|text-align/,
    );
  });

  it("keeps spreadsheet rows, merged headers, empty cells and safe formatting across reload", () => {
    const html = `<table onclick="bad()"><thead><tr><th colspan="2">Header</th></tr></thead>
      <tbody><tr><td style="background:url(https://tracker.example)"><b>A</b></td><td></td></tr>
      <tr><td rowspan="2">B</td><td>C<img src="https://tracker.example"></td></tr><tr><td>D</td></tr></tbody></table>`;
    const out = paste({ html, text: "not the table" });
    expect(out).toContain('<th colspan="2"');
    expect(out).toContain('<td rowspan="2"');
    expect(out).toContain("<strong>A</strong>");
    expect(out).not.toMatch(/tracker|bad\(|onclick|not the table/);
    expect(round(out)).toBe(out);
    expect(toText(fromHTML(editor(), out))).toBe("x\nHeader\nA\n\nB\nC\nD\n");
  });

  it("recognizes rectangular tab-separated text without interpreting HTML", () => {
    const out = paste({ text: 'Item\tCount\r\n"A\nB"\t2\r\n<test>\t\r\n' });
    expect(out.match(/<td /g)).toHaveLength(6);
    expect(out).toContain("A<br>B");
    expect(out).toContain("&lt;test&gt;");
    expect(round(out)).toBe(out);
    expect(paste({ text: "one\ttab" })).toBe("<p>xone\ttab</p>");
    expect(paste({ text: "one\ttab\nprose" })).not.toContain("<table");
  });

  it("keeps Office column widths but drops class names and external resources", () => {
    const html = `<html><head><style>td { background: url(https://tracker.example); }</style></head>
      <body><!--StartFragment--><table width="300"><colgroup><col width="150" span="2"></colgroup>
      <tr><td class="xl1">A</td><td class="xl2">B</td></tr><tr><td>12</td><td>23</td></tr>
      </table><!--EndFragment--></body></html>`;
    const out = paste({ html, text: "A\tB\n12\t23" });
    expect(out.match(/<td /g)).toHaveLength(4);
    expect(out).not.toMatch(/tracker|xl1/);
    expect(out.match(/<col width="150"/g)).toHaveLength(2);
    expect(out).toContain("table-layout: fixed; width: 300px");
    expect(toText(fromHTML(editor(), out))).toBe("x\nA\nB\n12\n23\n");
    expect(round(out)).toBe(out);
  });

  it("uses column widths over a merged heading and keeps missing and partial borders", () => {
    const html = `<table style="width:0px"><colgroup><col style="width:90px" width="80"><col width="180"></colgroup>
      <tr><td colspan="2" style="width:500px;border-left:0.5pt solid rgb(0,0,0)">Title</td></tr>
      <tr><td style="border-style:solid;border-color:#123456;border-width:0.5pt">A</td><td>B</td></tr></table>`;
    const out = paste({ html });
    const doc = new DOMParser().parseFromString(out, "text/html");
    expect(Array.from(doc.querySelectorAll("col"), (col) => col.width)).toEqual(["90", "180"]);
    expect(doc.querySelector("table")?.style.width).toBe("270px");
    expect(out).not.toContain("500px");
    const [title, a, b] = doc.querySelectorAll("td");
    expect(title.style.borderLeftWidth).toBe("0.5pt");
    expect(title.style.borderLeftColor).toBe("rgb(0, 0, 0)");
    expect(title.style.borderRightStyle).toBe("none");
    expect(a.style.borderBottomColor).toBe("rgb(18, 52, 86)");
    expect(a.style.borderTopWidth).toBe("0.5pt");
    expect(b.style.borderTopStyle).toBe("none");
    expect(round(out)).toBe(out);
  });

  it.each([
    '<table border="0"><tr><td>A</td><td>B</td></tr></table>',
    '<table><tr><td style="border:none">A</td><td style="border:none">B</td></tr></table>',
  ])("leaves an explicitly borderless table without a grid (%s)", (html) => {
    const out = paste({ html });
    expect(out.match(/border: none/g)).toHaveLength(2);
    expect(round(out)).toBe(out);
  });

  it.each([
    ['<style media="print">.cell{border:none}</style>', "rgb(153, 153, 153)"],
    ['<style type="text/plain">.cell{border:none}</style>', "rgb(153, 153, 153)"],
    [
      '<style>.cell{border:1px solid blue}</style><style media="print">.cell{border:none}</style>',
      "blue",
    ],
  ])("uses screen borders when pasted styles include %s", (styles, color) => {
    const html = `${styles}<table border="1"><tr><td class="cell">A</td><td class="cell">B</td></tr></table>`;
    const out = paste({ html });
    const doc = new DOMParser().parseFromString(out, "text/html");
    for (const cell of doc.querySelectorAll("td")) {
      expect(cell.style.borderRightStyle).toBe("solid");
      expect(cell.style.borderRightColor).toBe(color);
    }
    expect(round(out)).toBe(out);
  });

  it.each([
    ['border="1"', "", "border-right-color:red", "1px solid rgb(153, 153, 153)", "1px solid red"],
    ['border="1"', "", "border-right:none", "1px solid rgb(153, 153, 153)", "medium"],
    ['border="0"', "td{border:1px solid blue}", "border-right:none", "1px solid blue", "medium"],
    ['border="1" rules="none"', "", "border-right:1px solid red", "medium", "1px solid red"],
    [
      'border="0" rules="all"',
      "",
      "border-right:1px solid red",
      "1px solid rgb(153, 153, 153)",
      "1px solid red",
    ],
    [
      "",
      "td{border:1px solid teal!important}.x{border:1px solid red}.x{border-right-color:green!important}.x{border-right-color:purple}",
      "border-right:3px dashed blue",
      "1px solid teal",
      "1px solid green",
    ],
    [
      "",
      ".x{border:none!important}",
      "border:3px dashed blue!important",
      "medium",
      "3px dashed blue",
    ],
  ])(
    "merges table and cell borders for %s with %s and %s",
    (attrs, css, inline, aRight, bRight) => {
      const out = paste({
        html: `<style>${css}</style><table ${attrs}><tr><td>A</td><td class="x" style="${inline}">B</td></tr></table>`,
      });
      const [a, b] = new DOMParser().parseFromString(out, "text/html").querySelectorAll("td");
      expect(a.style.borderRight).toBe(aRight);
      expect(b.style.borderRight).toBe(bRight);
      expect(round(out)).toBe(out);
    },
  );

  it("imports an unconditional screen branch without consulting the viewport", () => {
    const out = paste({
      html: '<style media="(max-width: 600px)">td{border:none}</style><style media="print, screen">td{border:1px solid blue}</style><table><tr><td>A</td></tr></table>',
    });
    expect(out).toContain("border: 1px solid blue");
  });

  it.each([".xl65, .xl66", "TD, th", "th, .xl66", ".xl65, td, .xl65"])(
    "treats the simple border selector list %s like separate rules",
    (selectors) => {
      const out = paste({
        html: `<style>${selectors}{border:.5pt solid windowtext}</style>
        <table border="0"><tr><th class="xl65">A</th><td class="xl66" style="border-left:none">B</td></tr></table>`,
      });
      const [a, b] = new DOMParser()
        .parseFromString(out, "text/html")
        .querySelectorAll<HTMLElement>("th,td");
      expect(a.style.border).toBe("0.5pt solid black");
      expect(b.style.borderLeftStyle).toBe("none");
      expect([b.style.borderTop, b.style.borderRight, b.style.borderBottom]).toEqual(
        Array(3).fill("0.5pt solid black"),
      );
      expect(round(out)).toBe(out);
    },
  );

  it("keeps grouped none over table hints without extracting classes from complex selectors", () => {
    const out = paste({
      html: `<style>td,TH {border:none!important} table.no :is(.x, .a, .b){border:3px solid red!important}</style>
        <table border="1"><tr><td class="a">A</td><th>B</th></tr></table>`,
    });
    expect(out.match(/border: none/g)).toHaveLength(2);
    expect(round(out)).toBe(out);
  });

  it("keeps only the winning declarations of repeated and interleaved class borders", () => {
    const styles = `<style>${".a, .X{border:1pt solid windowtext}".repeat(250)}
      .b{border-right:2px dashed red;border-bottom:2px dotted blue}
      .a{border-right-color:green}</style>`;
    const doc = new DOMParser().parseFromString(styles, "text/html");
    const rules = tableRules(doc);
    expect(rules.get(".a")).toHaveProperty("size", 12);
    expect(rules.get(".X")).toHaveProperty("size", 12);
    expect(rules.has(".x")).toBe(false);
    const out = paste({
      html: `${styles}<table><tr><td class="b a" style="border-left:none">A</td></tr></table>`,
    });
    const cell = new DOMParser().parseFromString(out, "text/html").querySelector("td");
    expect(cell?.style.borderTop).toBe("1pt solid black");
    expect(cell?.style.borderRight).toBe("2px dashed green");
    expect(cell?.style.borderBottom).toBe("2px dotted blue");
    expect(cell?.style.borderLeftStyle).toBe("none");
  });

  it.each([
    '<tr><td width="100">A</td></tr><tr><td>B</td><td>C</td></tr>',
    '<tr><td rowspan="2" width="100">A</td><td width="100">B</td></tr><tr><td width="100">C</td><td width="100">D</td></tr>',
    '<thead><tr><th rowspan="2" width="80">A</th></tr></thead><tbody><tr><td width="80">B</td><td width="160">C</td></tr></tbody>',
  ])("leaves incomplete column widths on auto layout (%s)", (rows) => {
    const out = paste({ html: `<table>${rows}</table>` });
    expect(out).not.toMatch(/<colgroup|table-layout: fixed/);
    expect(round(out)).toBe(out);
  });

  it("keeps the full colgroup when the first row is shorter than later rows", () => {
    const out = paste({
      html: '<table><colgroup><col width="80"><col width="160"></colgroup><tr><td>A</td></tr><tr><td>B</td><td>C</td></tr></table>',
    });
    const doc = new DOMParser().parseFromString(out, "text/html");
    expect(Array.from(doc.querySelectorAll("col"), (col) => col.width)).toEqual(["80", "160"]);
    expect(doc.querySelector("table")?.style.width).toBe("240px");
    expect(round(out)).toBe(out);
  });

  it("infers column widths from a complete later row across row groups", () => {
    const out = paste({
      html: '<table><thead><tr><th>A</th></tr></thead><tbody><tr><td width="80">B</td><td width="160">C</td></tr></tbody></table>',
    });
    const doc = new DOMParser().parseFromString(out, "text/html");
    expect(Array.from(doc.querySelectorAll("col"), (col) => col.width)).toEqual(["80", "160"]);
    expect(doc.querySelector("table")?.style.width).toBe("240px");
    expect(round(out)).toBe(out);
  });

  it("accepts complete widths from unmerged cells and honors explicit border overrides", () => {
    const out = paste({
      html: '<table><tr><td style="width:72pt;border:2px dashed red;border-top:none">A</td><td width="130" style="border:0">B</td></tr></table>',
    });
    expect(out).toContain("width: 226px");
    const [a, b] = new DOMParser().parseFromString(out, "text/html").querySelectorAll("td");
    expect(a.style.borderTopStyle).toBe("none");
    expect(a.style.borderRightStyle).toBe("dashed");
    expect(a.style.borderRightColor).toBe("red");
    expect(b.style.borderLeftStyle).toBe("none");
    expect(round(out)).toBe(out);
  });

  it("rejects untrusted sizes and border syntax even in a Slate fragment", () => {
    const out = paste({
      html: '<table><colgroup><col width="999999" span="999999"></colgroup><tr><td style="width:1000000px;border:10000px solid red;border-image:url(https://tracker.example)">A</td></tr></table>',
    });
    expect(out).not.toMatch(/<col|tracker|10000|999999/);
    const cellStyle = {
      borderLeft: '1px solid red" onclick="x',
      border: "url(https://tracker.example)",
    };
    const td = { type: "td", cellStyle, children: [{ text: "A" }] };
    const table = { type: "table", children: [{ type: "tr", children: [td] }] };
    for (const colSizes of [[-1], [1e9], ['1" onclick="x'], [Infinity], Array(1024).fill(200)]) {
      expect(toHTML([{ ...table, colSizes }])).not.toMatch(/<col|onclick|tracker/);
    }
  });

  it("can continue typing below a table pasted into an empty message", () => {
    const e = editor();
    fromHTML(e, "");
    e.tf.select(e.api.end([]));
    e.tf.insertData(data({ html: "<table><tr><td>c</td></tr></table>" }));
    e.tf.insertText("after");
    expect(toHTML(e.children)).toBe(`${singleCell}<p>after</p>`);
  });

  it("plain text becomes paragraphs", () => {
    expect(paste({ text: "a\r\nb" })).toBe("<p>xa</p><p>b</p>");
  });

  it("accepts only this draft's CID images from a Slate fragment", () => {
    const cid = `img-${"0".repeat(32)}@godwit`;
    const png = "data:image/png;base64,iVBORw0KGgo=";
    const images = { [cid]: png };
    const sources = [`cid:${cid}`, `cid:${cid.replace("0", "1")}`, png, "https://t/x.png"];
    const html = sources.map((src) => `<img src="${src}">`).join("");
    expect(paste({ html, text: "fallback" }, images)).toBe("<p>xfallback</p>");
    const fragment = sources.map((url) => ({ type: "img", url, children: [{ text: "" }] }));
    expect(paste({ fragment, html }, images)).toBe(`<p>x</p><img src="cid:${cid}">`);
    const encoded = btoa(encodeURIComponent(JSON.stringify(fragment)));
    expect(paste({ html: `<span data-slate-fragment="${encoded}">${html}</span>` }, images)).toBe(
      `<p>x</p><img src="cid:${cid}">`,
    );
    expect(paste({ fragment, text: "fallback" })).toBe("<p>xfallback</p>");
  });

  it("a Slate fragment is held to the format set", () => {
    const fragment = [
      { type: "h1", children: [{ text: "H" }] },
      {
        type: "taskList",
        children: [{ type: "li", children: [{ type: "lic", children: [{ text: "t" }] }] }],
      },
      { type: "img", url: "https://t/x.png", children: [{ text: "" }] },
    ];
    expect(paste({ fragment, html: "<p>ignored</p>" })).toBe("<p>xH</p><p>t</p>");
  });
});

// Every text node of value with its path.
function texts(nodes: Descendant[], path: Path = []): [TText, Path][] {
  return nodes.flatMap((n, i) =>
    "text" in n ? [[n, [...path, i]] as [TText, Path]] : texts(n.children, [...path, i]),
  );
}

describe("⌘K plain text", () => {
  const cases: { name: string; html: string; text: string; start: number; end: number }[] =
    JSON.parse(shared);

  it.each(cases.map((c) => [c.name, c]))("%s: toText and offsets agree with Go", (_, c) => {
    const value: Value = fromHTML(editor(), c.html, true); // as Editor loads a draft
    const text = toText(value);
    expect(text).toBe(c.text);
    const offs = new Set<number>();
    for (const [n, path] of texts(value)) {
      for (let i = 0; i <= n.text.length; i++) {
        const o = offsetOf(value, { path, offset: i });
        offs.add(o);
        if (i < n.text.length) expect(text[o]).toBe(n.text[i]);
      }
    }
    expect(offs.has(c.start)).toBe(true);
    expect(offs.has(c.end)).toBe(true);
  });
});
