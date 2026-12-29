// In-page helper library injected into every document and frame via CDP
// (Page.addScriptToEvaluateOnNewDocument + a one-shot Runtime.evaluate).
//
// It defines `window.__openagentChrome` with the DOM-side primitives the
// structured tools need: page rows for observations, an element finder, a form
// setter, a text extractor and a document-local element map backed by WeakRef.
// page-view.js calls these through Runtime.evaluate in one exact frame context
// and turns the local numbers into refs that name the document they belong to.
//
// This is a self-contained IIFE with no extension APIs — it runs as ordinary
// page script under CDP.

export const PAGE_SCRIPT_VERSION = 3;

export const PAGE_SCRIPT = String.raw`
(function () {
  if (window.__openagentChrome?.version === 3) return;
  window.__openagentChromeLoaded = true;

  const MAX_ROWS = 20000;
  let counter = 0;
  const elementMap = Object.create(null);
  const reverseMap = new WeakMap();
  // Roots the page keeps closed. The host resolves them through the protocol.
  const closedRoots = new WeakMap();
  const inspectedHosts = new WeakSet();

  // WeakRef frees nodes but not their keys in a long-lived SPA.
  const retired = new FinalizationRegistry(function (id) { delete elementMap[id]; });
  function assignId(el) {
    const existing = reverseMap.get(el);
    if (existing && elementMap[existing]?.deref() === el) return existing;
    const id = ++counter;
    elementMap[id] = new WeakRef(el);
    retired.register(el, id);
    reverseMap.set(el, id);
    return id;
  }

  function resolve(id) {
    const el = elementMap[id]?.deref?.();
    if (!el || !el.isConnected || el.ownerDocument !== document) {
      delete elementMap[id];
      return null;
    }
    return el;
  }

  function shadowOf(el) { return el.shadowRoot || closedRoots.get(el) || null; }
  function composedParent(node) { return node.parentNode || node.host || null; }
  function composedContains(el, node) {
    for (let current = node; current; current = composedParent(current)) if (current === el) return true;
    return false;
  }

  const SKIPPED = new Set(["script", "style", "noscript", "template", "head"]);
  const TAG_TO_ROLE = {
    a: "link", button: "button", input: "textbox", textarea: "textbox",
    select: "combobox", img: "img", h1: "heading", h2: "heading", h3: "heading",
    h4: "heading", h5: "heading", h6: "heading", nav: "navigation", main: "main",
    header: "banner", footer: "contentinfo", aside: "complementary", form: "form",
    table: "table", tr: "row", th: "columnheader", td: "cell", ul: "list",
    ol: "list", li: "listitem", dialog: "dialog", details: "group",
    summary: "button", progress: "progressbar", meter: "meter", video: "video",
    audio: "audio", section: "region", article: "article", iframe: "iframe", frame: "iframe",
  };
  const INPUT_ROLES = {
    checkbox: "checkbox", radio: "radio", range: "slider", button: "button", image: "button",
    submit: "button", reset: "button", search: "searchbox", number: "spinbutton",
  };
  const INTERACTIVE_ROLES = new Set(["button","link","textbox","checkbox","radio","tab","menuitem","menuitemcheckbox",
    "menuitemradio","switch","combobox","slider","spinbutton","searchbox","option","treeitem"]);
  const NAMED_TAGS = new Set(["a","button","h1","h2","h3","h4","h5","h6","li","summary","label","th","td","span"]);

  function clean(value, limit) {
    const text = String(value ?? "").replace(/\s+/g, " ").trim();
    return limit && text.length > limit ? text.slice(0, limit - 1) + "…" : text;
  }
  function quote(value, limit) { return JSON.stringify(clean(value, limit)); }
  // Running text, saying how much is missing when it is cut.
  function excerpt(value) {
    const rest = value.length - 240;
    return rest > 40 ? JSON.stringify(value.slice(0, 240) + "…") + " +" + rest + " chars" : JSON.stringify(value);
  }

  function getRole(el) {
    const explicit = el.getAttribute("role");
    if (explicit) return clean(explicit, 40);
    const tag = el.tagName.toLowerCase();
    if (tag === "input") return INPUT_ROLES[(el.type || "text").toLowerCase()] || "textbox";
    return TAG_TO_ROLE[tag] || null;
  }

  function getAccessibleName(el) {
    function labelText(node) {
      if (!node) return "";
      // Text typed into a field is a value, never a label.
      if (node.isContentEditable || node.matches("select,textarea") ||
          node.querySelector("textarea,select,[contenteditable]")) return "";
      return node.textContent?.trim() || "";
    }
    const ariaLabel = el.getAttribute("aria-label");
    if (ariaLabel?.trim()) return ariaLabel.trim();

    const labelledBy = el.getAttribute("aria-labelledby");
    if (labelledBy) {
      const names = labelledBy.split(/\s+/)
        .map(function (id) { return labelText(document.getElementById(id)); })
        .filter(Boolean);
      if (names.length) return names.join(" ");
    }

    if (typeof el.placeholder === "string" && el.placeholder) return el.placeholder.trim();
    if (typeof el.title === "string" && el.title) return el.title.trim();
    if (typeof el.alt === "string" && el.alt) return el.alt.trim();

    // Avoid a full document selector query on every node with an ID.
    const label = el.labels?.[0] || el.closest("label");
    if (label) {
      const own = labelText(label);
      if (own) return own;
      // A label that wraps its own text area or list: only its direct text.
      const direct = Array.from(label.childNodes).filter(function (n) { return n.nodeType === 3; })
        .map(function (n) { return n.nodeValue; }).join(" ").trim();
      if (direct) return direct;
    }

    const tag = el.tagName.toLowerCase();
    if (tag === "input" && ["submit", "button", "reset"].includes(el.type) && el.value) return el.value;
    if (NAMED_TAGS.has(tag)) {
      const text = labelText(el);
      if (text && text.length < 200) return text;
    }
    return "";
  }

  function isInteractive(el) {
    const tag = el.tagName.toLowerCase();
    if (["a","button","input","textarea","select","summary","details"].includes(tag)) return true;
    const role = el.getAttribute("role");
    if (role && INTERACTIVE_ROLES.has(role)) return true;
    if (el.tabIndex >= 0 && tag !== "iframe" && tag !== "frame") return true;
    if (el.onclick || el.getAttribute("onclick")) return true;
    if (el.contentEditable === "true") return true;
    return false;
  }

  function isVisible(el) {
    if (el.checkVisibility) return el.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true });
    if (el.offsetParent === null && el.tagName !== "BODY" && getComputedStyle(el).position !== "fixed") return false;
    const style = getComputedStyle(el);
    return style.display !== "none" && style.visibility !== "hidden";
  }

  function isDisabled(el) {
    return Boolean(el.disabled || el.matches(":disabled") || el.getAttribute("aria-disabled") === "true");
  }

  // Passwords, one-time codes and card data stay out of every text view.
  function isSecret(el) {
    if (el.type === "password") return true;
    return /(^|\s)(cc-(?!name|type)\S*|one-time-code|current-password|new-password)(\s|$)/i.test(el.getAttribute("autocomplete") || "");
  }

  function fieldState(el, tag) {
    if (tag === "select") {
      const all = Array.from(el.options);
      const chosen = all.filter(function (o) { return o.selected; }).map(function (o) { return clean(o.textContent, 60); });
      const state = " = " + JSON.stringify(chosen.join(", "));
      const labels = all.map(function (o) { return clean(o.textContent, 40); });
      if (all.length > 1 && labels.join("|").length <= 80) return state + " of " + JSON.stringify(labels.join("|"));
      return state + " (" + all.length + " options)";
    }
    if (tag === "input" || tag === "textarea") {
      const type = (el.type || "").toLowerCase();
      if (type === "checkbox" || type === "radio") return " checked=" + el.checked;
      if (type === "file") return " files=" + quote(Array.from(el.files || []).map(function (f) { return f.name; }).join(", "), 100);
      if (["button","submit","reset","image","hidden"].includes(type)) return "";
      if (isSecret(el)) return (type === "password" ? " password" : " secret") + (el.value ? " filled" : " empty");
      return el.value ? " = " + quote(el.value, 100) : "";
    }
    if (el.isContentEditable) {
      const value = clean(el.innerText, 100);
      return value ? " = " + JSON.stringify(value) : "";
    }
    return "";
  }

  function flags(el) {
    let out = "";
    if (isDisabled(el)) out += " disabled";
    if (el.readOnly && !["checkbox","radio"].includes(el.type)) out += " readonly";
    if (el === el.getRootNode().activeElement && document.activeElement !== document.body) out += " focused";
    for (const key of ["checked","expanded","selected","pressed","invalid","current"]) {
      const state = el.getAttribute("aria-" + key);
      if (state && (state !== "false" || ["checked","expanded","pressed"].includes(key))) out += " " + key + "=" + clean(state, 20);
    }
    return out;
  }

  // ── Viewport rows ───────────────────────────────────────────────────────
  // A row is [kind, indent, text, id]. Kinds: c control, s structure, t text,
  // f frame. Only rows that can be acted on or expanded carry an id.
  function compactRows(root, options) {
    const rows = [];
    const scoped = Boolean(options.ref);
    const clip = [0, 0, innerWidth, innerHeight];
    // A frame can be larger than the part of it the tab shows.
    if (options.clip) for (const i of [0, 1, 2, 3]) clip[i] = i < 2 ? Math.max(clip[i], options.clip[i]) : Math.min(clip[i], options.clip[i]);
    let styled = 0;
    let deeper = 0;
    const limit = options.depth ?? 200;

    function inside(rect) {
      return rect.width > 0 && rect.height > 0 &&
        (scoped || (rect.bottom > clip[1] && rect.top < clip[3] && rect.right > clip[0] && rect.left < clip[2]));
    }
    function push(kind, indent, text, el) {
      if (rows.length < 1500) rows.push([kind, indent, text, el ? assignId(el) : 0]);
      else rows.more = (rows.more || 0) + 1;
    }
    function inline(node) {
      const display = getComputedStyle(node).display;
      return display.startsWith("inline") || display === "contents";
    }
    // Text of one block, joining its inline children and leaving out the
    // blocks inside it, which produce their own rows.
    function blockText(el) {
      let text = "", own = false, blocks = false, prose = false;
      const consumed = [];
      for (const node of el.childNodes) {
        if (node.nodeType === 3) {
          if (node.nodeValue.trim()) own = true;
          text += node.nodeValue;
        } else if (node.nodeType === 1 && !SKIPPED.has(node.tagName.toLowerCase())) {
          if (!node.matches("input,select,textarea,iframe,img,svg") && inline(node) && !node.querySelector("input,select,textarea,iframe,[contenteditable]")) {
            // Boxes placed next to each other are separate items, not one sentence.
            const box = getComputedStyle(node).display.startsWith("inline-");
            if (box) blocks = true;
            if (!box && !isInteractive(node)) prose = true;
            if (isVisible(node)) text += box ? " " + (node.innerText ?? "") + " " : node.innerText ?? "";
            consumed.push(node);
          } else { blocks = true; text += " "; }
        }
      }
      if (!own && (blocks || !prose)) return null;
      const value = clean(text);
      return value ? { value, consumed } : null;
    }

    // shown: its text is already in a row. held: inside a control.
    function walk(el, depth, indent, shown, held) {
      if (el.nodeType !== 1) return;
      const tag = el.tagName.toLowerCase();
      if (SKIPPED.has(tag) || el.inert || el.getAttribute("aria-hidden") === "true") return;
      if (depth > limit) { deeper++; return; }
      const role = getRole(el);
      const interactive = isInteractive(el);
      const rect = el.getBoundingClientRect();
      const visible = inside(rect) && isVisible(el);
      let covered = shown, inControl = held;
      const consumed = new Set();

      if (visible && role === "iframe" && (tag === "iframe" || tag === "frame")) {
        if (rect.width > 8 && rect.height > 8 && rows.length < 1500) {
          push("f", indent, "iframe" + (el.title || el.name ? " " + quote(el.title || el.name, 60) : ""), el);
          rows[rows.length - 1].push([rect.x + el.clientLeft, rect.y + el.clientTop]);
        }
        return;
      }
      if (visible && interactive) {
        let name = getAccessibleName(el);
        if (!name && !el.isContentEditable && !["input","select","textarea"].includes(tag)) {
          // A focusable container is not named after everything inside it.
          if (INTERACTIVE_ROLES.has(role) || !el.querySelector("a,button,input,select,textarea,[contenteditable]")) name = el.innerText;
        }
        const label = clean(name, 100);
        push("c", indent, (role || (["summary","details"].includes(tag) ? tag : "clickable")) + (label ? " " + JSON.stringify(label) : "") + fieldState(el, tag) + flags(el), el);
        if (tag === "select" || tag === "textarea" || el.isContentEditable) return;
        if (INTERACTIVE_ROLES.has(role)) { inControl = true; if (label) covered = true; }
      } else if (visible && ["heading","status","alert","dialog","alertdialog","progressbar","meter"].includes(role)) {
        const container = role.endsWith("dialog");
        let name = getAccessibleName(el);
        if (!name && !container && !el.isContentEditable && !el.querySelector("textarea,select,[contenteditable]")) name = el.innerText || "";
        const amount = role === "progressbar" || role === "meter" ? el.value ?? el.getAttribute("aria-valuenow") : null;
        push("s", indent, role + (clean(name) ? " " + quote(name, 160) : "") + (amount == null ? "" : " " + amount));
        if (!container && clean(name)) covered = true;
      } else if (visible && tag === "img") {
        const name = getAccessibleName(el);
        if (name && !shown) push("t", indent, "img " + quote(name, 80));
      } else if (visible) {
        const label = tag === "label" && el.control ? el.control : null;
        if (label && !shown) {
          const box = label.getBoundingClientRect();
          // A styled checkbox often hides the real input: act on its label.
          if (!isVisible(label) || box.width < 3 || box.height < 3) {
            push("c", indent, (getRole(label) || "control") + " " + quote(el.innerText, 100) + fieldState(label, label.tagName.toLowerCase()) + flags(label), el);
          }
          covered = true;
        } else if (!label && !held && ++styled <= 20000 && getComputedStyle(el).cursor === "pointer" &&
            (!el.parentElement || getComputedStyle(el.parentElement).cursor !== "pointer")) {
          // Framework listeners leave no trace in the DOM. The pointer cursor does.
          push("c", indent, "clickable" + (clean(el.innerText) ? " " + quote(el.innerText, 100) : ""), el);
          covered = inControl = true;
        } else if (shown) {
          // Nothing to add: only controls below this element are new.
        } else if (tag === "tr") {
          const cells = Array.from(el.cells).filter(function (c) { return !c.querySelector("input,select,textarea"); })
            .map(function (c) { return clean(c.innerText, 60); }).filter(Boolean);
          if (cells.length) { push("t", indent, quote(cells.join(" | "), 240)); covered = true; }
        } else {
          const block = blockText(el);
          if (block) {
            push("t", indent, excerpt(block.value));
            for (const node of block.consumed) consumed.add(node);
          }
        }
      }
      const shadow = shadowOf(el);
      if (shadow) for (const child of shadow.children) walk(child, depth + 1, indent, covered, inControl);
      for (const child of el.children) walk(child, depth + 1, indent, covered || consumed.has(child), inControl);
    }
    walk(root, 0, 0, false, false);
    return { rows, more: rows.more || 0, deeper };
  }

  // ── Whole-document rows ─────────────────────────────────────────────────
  function documentRows(root, options) {
    const rows = [];
    const all = options.filter !== "interactive";
    const limit = options.depth ?? Infinity;
    let deeper = 0, more = 0, styled = 0;

    function walk(el, depth, indent) {
      if (el.nodeType !== 1) return;
      const tag = el.tagName.toLowerCase();
      if (SKIPPED.has(tag)) return;
      if (depth > limit) { deeper += 1 + el.querySelectorAll("*").length; return; }
      const role = getRole(el);
      const frame = tag === "iframe" || tag === "frame";
      let interactive = isInteractive(el);
      const visible = isVisible(el);
      if (!interactive && visible && !frame && ++styled <= 20000 && getComputedStyle(el).cursor === "pointer" &&
          el.parentElement && getComputedStyle(el.parentElement).cursor !== "pointer") interactive = true;
      const show = visible && (all || interactive || frame);
      const name = show ? getAccessibleName(el) : "";
      const shouldShow = show && (!all || role || name || interactive);
      if (shouldShow) {
        let line = role || (interactive ? "clickable" : "");
        const label = name || (line === "clickable" ? el.innerText : "");
        if (label) line += (line ? " " : "") + quote(label, 100);
        if (tag === "a" && el.href) line += ' href="' + el.href.slice(0, 500) + '"';
        if (tag === "img" && el.src) line += ' src="' + el.src.slice(0, 100) + '"';
        if (tag === "input") line += ' type="' + (el.type || "text") + '"';
        if (tag === "select") {
          const options = Array.from(el.options).map(function (o) { return (o.selected ? "*" : " ") + o.value + '="' + o.textContent.trim() + '"'; });
          const shown = options.slice(0, 300);
          line += " options=[" + shown.join(", ") + (options.length > shown.length ? ", … " + (options.length - shown.length) + " more" : "") + "]";
        } else if (["input","textarea"].includes(tag) || el.isContentEditable) line += fieldState(el, tag);
        line += flags(el);
        if (rows.length < MAX_ROWS) rows.push([frame ? "f" : "c", indent, line, assignId(el)]);
        else more++;
      }
      if (frame) return;
      if (all && show && !name && tag !== "textarea" && tag !== "option" && !el.isContentEditable) {
        const own = clean(Array.from(el.childNodes).filter(function (n) { return n.nodeType === 3; }).map(function (n) { return n.nodeValue; }).join(" "));
        if (own) { if (rows.length < MAX_ROWS) rows.push(["t", shouldShow ? indent + 1 : indent, excerpt(own), 0]); else more++; }
      }
      const next = shouldShow ? indent + 1 : indent;
      const shadow = shadowOf(el);
      if (shadow) for (const child of shadow.children) walk(child, depth + 1, next);
      for (const child of el.children) walk(child, depth + 1, next);
    }
    walk(root, 0, 0);
    return { rows, more, deeper };
  }

  function snapshot(options) {
    options = options || {};
    let root = document.body || document.documentElement;
    if (options.ref) {
      root = resolve(options.ref);
      if (!root) return { error: "gone" };
    }
    pendingHosts = closedHosts();
    const base = { hosts: pendingHosts.length, state: document.readyState, url: location.href, title: document.title, hidden: document.hidden,
      view: [innerWidth, innerHeight, Math.round(scrollY), document.scrollingElement?.scrollHeight || innerHeight, Math.round(scrollX)] };
    if (!root) return { ...base, rows: [], more: 0, deeper: 0 };
    return { ...base, ...(options.filter === "compact" ? compactRows(root, options) : documentRows(root, options)) };
  }

  // Elements that may hold a closed shadow root: ask the protocol once each.
  function closedHosts() {
    const out = [];
    const visit = function (root) {
      for (const el of root.querySelectorAll("*")) {
        const inner = shadowOf(el);
        if (inner) { visit(inner); continue; }
        if (out.length >= 50 || inspectedHosts.has(el)) continue;
        const custom = el.localName.includes("-");
        if (custom || (["div","span","section","article","main","aside"].includes(el.localName) && !el.firstElementChild && !el.textContent.trim() && el.offsetHeight > 0)) out.push(el);
      }
    };
    if (document.documentElement) visit(document);
    for (const el of out) inspectedHosts.add(el);
    return out;
  }
  let pendingHosts = [];
  function takeHosts() { return pendingHosts; }
  function openClosedRoot(host, root) { closedRoots.set(host, root); }

  // ── Text ────────────────────────────────────────────────────────────────
  // Visible text with line breaks between blocks, through shadow roots
  // (modern sites render posts and comments inside them, which textContent
  // alone would miss).
  const BLOCKS = new Set(["p","div","section","article","main","header","footer","aside","nav","ul","ol","li","table","tr",
    "h1","h2","h3","h4","h5","h6","pre","blockquote","form","fieldset","dl","dt","dd","figure","figcaption","details","summary","br","hr","address"]);
  function deepText(root) {
    let out = "";
    const walk = function (node) {
      if (node.nodeType === 3) { out += node.nodeValue.replace(/\s+/g, " "); return; }
      if (node.nodeType !== 1) return;
      const tag = node.tagName.toLowerCase();
      if (SKIPPED.has(tag) || tag === "svg" || tag === "select" || tag === "textarea") return;
      if (node !== root && node.checkVisibility && !node.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true }) &&
          getComputedStyle(node).display !== "contents") return;
      const block = BLOCKS.has(tag);
      if (block) out += "\n"; else if (tag === "td" || tag === "th") out += " ";
      const shadow = shadowOf(node);
      if (shadow) { for (const child of shadow.childNodes) walk(child); out += " "; }
      for (const child of node.childNodes) walk(child);
      if (block) out += "\n"; else if (tag === "td" || tag === "th") out += " ";
    };
    walk(root);
    return out.replace(/[^\S\n]+/g, " ").replace(/ ?\n ?/g, "\n").replace(/\n{2,}/g, "\n").trim();
  }

  function textSource() {
    const main = Array.from(document.querySelectorAll('main,[role="main"]')).filter(isVisible);
    if (main.length === 1) return main[0];
    const articles = Array.from(document.querySelectorAll("article")).filter(isVisible)
      .filter(function (el) { return !el.parentElement?.closest("article"); });
    if (articles.length === 1) return articles[0];
    if (articles.length > 1) {
      // A list of teasers: the container they share, not the first of them.
      let common = articles[0].parentElement;
      while (common && !articles.every(function (el) { return common.contains(el); })) common = common.parentElement;
      return common || document.body;
    }
    for (const selector of ['[class*="articleBody"]','[class*="post-content"]','[class*="entry-content"]',"shreddit-post","#content",".content"]) {
      const found = Array.from(document.querySelectorAll(selector)).filter(isVisible);
      if (found.length === 1) return found[0];
    }
    return document.body;
  }

  function getPageText() {
    let source = textSource() || document.documentElement;
    let text = source ? deepText(source) : "";
    // Fallback: if the chosen container yielded almost nothing (heavily
    // shadow-slotted layouts), read the whole body deeply.
    if (text.length < 40 && source !== document.body && document.body) {
      source = document.body;
      text = deepText(source);
    }
    const frames = Array.from(document.querySelectorAll("iframe")).filter(isVisible)
      .filter(function (el) { return el.offsetWidth > 8 && el.offsetHeight > 8; }).slice(0, 12).map(assignId);
    return { title: document.title || "", url: location.href, sourceTag: source ? source.tagName.toLowerCase() : "body", text, frames };
  }

  // ── Find ────────────────────────────────────────────────────────────────
  const FILLER = new Set(["the","a","an","of","for","to","on","with","containing","that","says","element","this"]);
  const ROLE_WORDS = {
    button: ["button"], link: ["link"], box: ["textbox","searchbox","combobox","checkbox"], field: ["textbox","searchbox","combobox","spinbutton"],
    input: ["textbox","searchbox","combobox","spinbutton"], textbox: ["textbox","searchbox"], searchbox: ["searchbox"],
    checkbox: ["checkbox","switch"], dropdown: ["combobox"], select: ["combobox"], combobox: ["combobox"], menu: ["menuitem","combobox"],
    heading: ["heading"], title: ["heading"], tab: ["tab"], image: ["img"], picture: ["img"], img: ["img"], icon: ["img","button"],
    radio: ["radio"], slider: ["slider"], toggle: ["switch","checkbox"], switch: ["switch"], dialog: ["dialog","alertdialog"],
  };
  function words(value) { return clean(value).toLowerCase().split(/[^\p{L}\p{N}]+/u).filter(Boolean); }

  function findElements(query) {
    const phrase = clean(query).toLowerCase();
    if (!phrase) return { matches: [], total: 0, frames: [] };
    const asked = words(phrase);
    const terms = asked.filter(function (word) { return !FILLER.has(word); });
    if (!terms.length) terms.push(...asked);
    const matches = [];
    const frames = [];
    let total = 0;

    function* collectAll(root) {
      for (const el of root.querySelectorAll("*")) {
        yield el;
        const shadow = shadowOf(el);
        if (shadow) yield* collectAll(shadow);
      }
    }

    for (const el of collectAll(document)) {
      const tag = el.tagName.toLowerCase();
      if (SKIPPED.has(tag) || !isVisible(el)) continue;
      if (tag === "iframe" || tag === "frame") { if (frames.length < 12) frames.push(assignId(el)); }
      const role = getRole(el) || "";
      const name = getAccessibleName(el) || "";
      const text = (el.textContent ? el.textContent.trim() : "").substring(0, 200);
      const secret = isSecret(el);
      const attributes = [el.placeholder, el.getAttribute("aria-label"), el.title, el.name, el.alt,
        ["input","textarea"].includes(tag) && !secret ? el.value : ""].filter(function (v) { return typeof v === "string"; }).join(" ");
      const content = (name + " " + text + " " + attributes).toLowerCase();
      const own = (role + " " + (el.type || "") + " " + tag).toLowerCase();
      const interactive = isInteractive(el);
      const roleMatch = function (word) { return ROLE_WORDS[word]?.includes(role) || own.split(" ").includes(word); };
      let score = 0, hits = terms.length;
      if ((own + " " + content).includes(phrase)) score = 8;
      else {
        const available = new Set(words(content));
        hits = terms.filter(function (word) {
          return roleMatch(word) || available.has(word) || (word.length > 2 && content.includes(word));
        }).length;
        // "log in button" also names a "Login" button.
        const solid = terms.filter(function (word) { return !roleMatch(word); }).join("");
        if (hits < terms.length && solid.length > 3 && available.has(solid)) hits = terms.length;
        if (!hits || hits < terms.length / 2) continue;
        score = 4;
      }
      const complete = hits === terms.length;
      if (complete) total++; else score += hits - 20;
      if (interactive) score += 4;
      if (terms.some(roleMatch)) score += 3;
      if (name.toLowerCase() === phrase) score += 2;
      // Prefer the smallest element that carries the text.
      if (text.length > 100) score -= 1;
      matches.push({ el, role: role || tag, name: clean(name || text, 80), score });
      if (matches.length > 200) { matches.sort(function (a, b) { return b.score - a.score; }); matches.length = 100; }
    }
    matches.sort(function (a, b) { return b.score - a.score; });
    // Resolve geometry and retain only the matches the caller can receive.
    const complete = matches.filter(function (match) { return match.score > 0; });
    return { total, frames, matches: (complete.length ? complete : matches).slice(0, 20).map(function (match) {
      const rect = match.el.getBoundingClientRect();
      return { id: assignId(match.el), role: match.role, name: match.name, score: match.score,
        x: Math.round(rect.x + rect.width / 2), y: Math.round(rect.y + rect.height / 2) };
    }) };
  }

  // ── Forms ───────────────────────────────────────────────────────────────
  function findInputInside(el) {
    const tag = el.tagName.toLowerCase();
    if (["input","textarea","select"].includes(tag) || el.isContentEditable) return [el];
    const found = [];
    function collect(root) {
      for (const child of root.querySelectorAll("*")) {
        const tag = child.tagName.toLowerCase();
        const editingHost = child.isContentEditable && !(child.parentElement && child.parentElement.isContentEditable);
        if ((["input","textarea","select"].includes(tag) || editingHost) &&
            isVisible(child) && !found.includes(child)) found.push(child);
        const shadow = shadowOf(child);
        if (shadow) collect(shadow);
      }
    }
    collect(el);
    const shadow = shadowOf(el);
    if (shadow) collect(shadow);
    if (!found.length && tag === "label" && el.control) return [el.control];
    return found;
  }

  function setFormValue(id, value) {
    const el = resolve(id);
    if (!el) return { error: "gone" };

    const targets = findInputInside(el);
    if (targets.length !== 1) return { error: targets.length ?
      "Ambiguous form target: multiple editable fields. Use the field's own ref." :
      "The referenced element contains no editable field." };
    const target = targets[0];
    if (isDisabled(target) || target.readOnly) return { error: "The target field is disabled or read-only." };
    const tag = target.tagName.toLowerCase();
    const type = (target.type || "").toLowerCase();
    const toggle = type === "checkbox" || type === "radio";
    if (!isVisible(target) && !(toggle && target.labels?.length && isVisible(target.labels[0]))) return { error: "The target field is not visible." };

    if (tag === "select") {
      const options = Array.from(target.options);
      let matches = options.filter(function (o) { return o.value === String(value); });
      if (!matches.length) matches = options.filter(function (o) { return o.textContent.trim() === String(value); });
      if (matches.length !== 1 || matches[0].disabled ||
          (matches[0].parentElement && matches[0].parentElement.disabled)) {
        const names = options.slice(0, 20).map(function (o) { return clean(o.textContent, 40); }).join(" | ");
        return { error: "Select option is missing, ambiguous, or disabled. Options: " + names + (options.length > 20 ? " … " + (options.length - 20) + " more" : "") };
      }
      target.value = matches[0].value;
    } else if (toggle) {
      if (typeof value !== "boolean" && value !== "true" && value !== "false") {
        return { error: "Checkbox/radio values must be boolean or true/false." };
      }
      const shouldCheck = typeof value === "boolean" ? value : value === "true";
      if (type === "radio" && target.checked && !shouldCheck) {
        return { error: "Choose another radio option to change the selection." };
      }
      if (target.checked !== shouldCheck) target.click();
      if (target.checked !== shouldCheck) return { error: "The field did not accept the requested state." };
      return { success: true, checked: target.checked };
    } else if (target.isContentEditable) {
      target.textContent = String(value);
    } else if (["input","textarea"].includes(tag)) {
      if (["file","button","submit","reset","image","hidden"].includes(type)) {
        return { error: "This input type is not editable through form_input." };
      }
      const proto = tag === "textarea" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      const setter = Object.getOwnPropertyDescriptor(proto, "value") ? Object.getOwnPropertyDescriptor(proto, "value").set : null;
      if (setter) setter.call(target, String(value));
      else target.value = String(value);
    } else {
      return { error: "The target is not an editable field." };
    }

    target.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
    target.dispatchEvent(new Event("change", { bubbles: true, composed: true }));
    return { success: true };
  }

  // ── Pointer targets ─────────────────────────────────────────────────────
  function hitTest(x, y) {
    let hit = document.elementFromPoint(x, y);
    for (;;) {
      const shadow = hit && shadowOf(hit);
      const inner = shadow?.elementFromPoint?.(x, y);
      if (!inner || inner === hit) return hit;
      hit = inner;
    }
  }
  function describe(el) {
    return (getRole(el) || el.tagName.toLowerCase()) + (getAccessibleName(el) ? " " + quote(getAccessibleName(el), 60) : "");
  }

  function getPoint(id) {
    const el = resolve(id);
    if (!el) return { error: "gone" };
    if (!isVisible(el)) return { error: "it is not visible" };
    if (isDisabled(el)) return { error: "it is disabled" };
    el.scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" });
    let blocker = null;
    // The center of a wrapped inline link can fall outside the link itself.
    for (const rect of [el.getBoundingClientRect(), el.getClientRects()[0]]) {
      if (!rect || rect.width <= 0 || rect.height <= 0) continue;
      const x = Math.round(rect.x + rect.width / 2);
      const y = Math.round(rect.y + rect.height / 2);
      const hit = hitTest(x, y);
      if (hit && composedContains(el, hit)) return { x, y, hidden: document.hidden };
      blocker = hit || blocker;
    }
    return { error: blocker ? "it is covered by " + describe(blocker) : "it has no visible area" };
  }

  // Translate a point inside a frame element into this document.
  function framePoint(id, x, y) {
    const el = resolve(id);
    if (!el) return { error: "gone" };
    const place = function () {
      const rect = el.getBoundingClientRect();
      const style = getComputedStyle(el);
      const scale = el.offsetWidth ? rect.width / el.offsetWidth : 1;
      return [Math.round(rect.x + (el.clientLeft + parseFloat(style.paddingLeft || 0) + x) * scale),
        Math.round(rect.y + (el.clientTop + parseFloat(style.paddingTop || 0) + y) * scale)];
    };
    let point = place();
    if (point[0] < 0 || point[1] < 0 || point[0] >= innerWidth || point[1] >= innerHeight) {
      window.scrollBy({ left: point[0] - innerWidth / 2, top: point[1] - innerHeight / 2, behavior: "instant" });
      point = place();
    }
    const hit = hitTest(point[0], point[1]);
    if (hit !== el) return { error: hit ? "its frame is covered by " + describe(hit) : "its frame is outside the viewport" };
    return { x: point[0], y: point[1], hidden: document.hidden };
  }

  // Chromium can wait indefinitely for compositor wheel acknowledgements in
  // a hidden tab. Select one scroll path before dispatch, never retry a wheel.
  function scrollBackground(x, y, dx, dy, modifiers) {
    if (!document.hidden) return "wheel";
    if (modifiers) return "modifiers";
    let el = hitTest(x, y);
    if (!el) return "outside";
    while (el && el !== document.scrollingElement) {
      const style = getComputedStyle(el);
      const overflow = dy ? style.overflowY : style.overflowX;
      const scrollable = dy ? el.scrollHeight > el.clientHeight : el.scrollWidth > el.clientWidth;
      if (scrollable && ["scroll","auto","overlay"].includes(overflow)) break;
      el = el.parentElement || el.getRootNode().host;
    }
    const scroller = el || document.scrollingElement;
    if (!scroller) return "outside";
    scroller.scrollBy({left: dx, top: dy, behavior: "instant"});
    return "scrolled";
  }

  function scrollToElement(id) {
    const el = resolve(id);
    if (!el) return false;
    el.scrollIntoView({ block: "center", behavior: "instant" });
    return true;
  }

  // Where inserted text would go: "editable", "none", or the frame with focus.
  function focusTarget() {
    let el = document.activeElement;
    while (el && shadowOf(el)?.activeElement) el = shadowOf(el).activeElement;
    if (!el || el === document.body || el === document.documentElement) return { kind: document.designMode === "on" ? "editable" : "none" };
    if (["IFRAME","FRAME"].includes(el.tagName)) return { kind: "frame", id: assignId(el) };
    if (el.localName.includes("-") && !shadowOf(el)) return { kind: "unknown" };
    if (el.isContentEditable) return { kind: "editable" };
    const editable = ["INPUT","TEXTAREA"].includes(el.tagName) && !el.readOnly && !el.disabled &&
      !["checkbox","radio","button","submit","reset","image","file","range","color"].includes(el.type);
    return { kind: editable ? "editable" : "none" };
  }

  window.__openagentChrome = { version: 3, snapshot, getPageText, findElements, setFormValue, getPoint, framePoint,
    scrollBackground, scrollToElement, focusTarget, takeHosts, openClosedRoot, resolve, elementMap };
})();
`;
