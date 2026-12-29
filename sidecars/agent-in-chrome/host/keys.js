// Key names to complete CDP key events (US layout).
//
// Chromium derives native behavior from the virtual key code and the character
// text, not from the key name. An event carrying only a name reaches keydown
// listeners but never submits a form, deletes a character or moves the caret.

const MODIFIERS = {
  alt: 1, option: 1, ctrl: 2, control: 2, meta: 4, win: 4, windows: 4, super: 4, shift: 8,
};
const MODIFIER_KEYS = [
  { bit: 2, key: "Control", code: "ControlLeft", windowsVirtualKeyCode: 17 },
  { bit: 1, key: "Alt", code: "AltLeft", windowsVirtualKeyCode: 18 },
  { bit: 4, key: "Meta", code: "MetaLeft", windowsVirtualKeyCode: 91 },
  { bit: 8, key: "Shift", code: "ShiftLeft", windowsVirtualKeyCode: 16 },
];

// name (lowercase, separators removed) -> [key, virtual key code, text, code]
const NAMED = {
  enter: ["Enter", 13, "\r"], tab: ["Tab", 9], escape: ["Escape", 27], backspace: ["Backspace", 8],
  delete: ["Delete", 46], insert: ["Insert", 45], space: [" ", 32, " ", "Space"],
  arrowleft: ["ArrowLeft", 37], arrowup: ["ArrowUp", 38], arrowright: ["ArrowRight", 39], arrowdown: ["ArrowDown", 40],
  home: ["Home", 36], end: ["End", 35], pageup: ["PageUp", 33], pagedown: ["PageDown", 34],
  contextmenu: ["ContextMenu", 93],
};
for (let i = 1; i <= 12; i++) NAMED[`f${i}`] = [`F${i}`, 111 + i];
const ALIASES = {
  return: "enter", esc: "escape", del: "delete", ins: "insert", spacebar: "space", menu: "contextmenu",
  up: "arrowup", down: "arrowdown", left: "arrowleft", right: "arrowright", pgup: "pageup", pgdn: "pagedown",
};

// character without shift, character with shift, code, virtual key code
const PUNCTUATION = [
  [";", ":", "Semicolon", 186], ["=", "+", "Equal", 187], [",", "<", "Comma", 188], ["-", "_", "Minus", 189],
  [".", ">", "Period", 190], ["/", "?", "Slash", 191], ["`", "~", "Backquote", 192], ["[", "{", "BracketLeft", 219],
  ["\\", "|", "Backslash", 220], ["]", "}", "BracketRight", 221], ["'", '"', "Quote", 222],
];
const CHARACTERS = new Map([[" ", { code: "Space", vk: 32, plain: " ", shifted: " " }]]);
const addCharacter = (plain, shifted, code, vk) => {
  for (const character of [plain, shifted]) CHARACTERS.set(character, { code, vk, plain, shifted });
};
for (const row of PUNCTUATION) addCharacter(...row);
[...")!@#$%^&*("].forEach((shifted, digit) => addCharacter(String(digit), shifted, `Digit${digit}`, 48 + digit));
for (let i = 65; i <= 90; i++) {
  const upper = String.fromCharCode(i);
  addCharacter(upper.toLowerCase(), upper, `Key${upper}`, i);
}

// macOS resolves editing shortcuts in the application, not in the renderer, so
// a synthetic event must name the editing command. Keyed by modifiers and code.
const MAC_COMMANDS = {
  "4:KeyA": "selectAll", "4:KeyC": "copy", "4:KeyX": "cut", "4:KeyV": "paste", "4:KeyZ": "undo", "12:KeyZ": "redo",
  "4:Backspace": "deleteToBeginningOfLine", "1:Backspace": "deleteWordBackward", "1:Delete": "deleteWordForward",
  "4:ArrowLeft": "moveToLeftEndOfLine", "4:ArrowRight": "moveToRightEndOfLine",
  "4:ArrowUp": "moveToBeginningOfDocument", "4:ArrowDown": "moveToEndOfDocument",
  "1:ArrowLeft": "moveWordLeft", "1:ArrowRight": "moveWordRight",
  "12:ArrowLeft": "moveToLeftEndOfLineAndModifySelection", "12:ArrowRight": "moveToRightEndOfLineAndModifySelection",
  "12:ArrowUp": "moveToBeginningOfDocumentAndModifySelection", "12:ArrowDown": "moveToEndOfDocumentAndModifySelection",
  "9:ArrowLeft": "moveWordLeftAndModifySelection", "9:ArrowRight": "moveWordRightAndModifySelection",
  "2:KeyA": "moveToBeginningOfParagraph", "2:KeyE": "moveToEndOfParagraph", "2:KeyK": "deleteToEndOfParagraph",
};

function modifierBit(name, platform) {
  const lower = name.toLowerCase();
  // One spelling for the platform's shortcut key: Command on macOS, Control elsewhere.
  if (["cmd", "command", "controlormeta", "cmdorctrl", "mod"].includes(lower)) return platform === "darwin" ? 4 : 2;
  return MODIFIERS[lower];
}

export function parseModifiers(text, platform = process.platform) {
  let modifiers = 0;
  for (const part of String(text || "").split("+").map((item) => item.trim()).filter(Boolean)) {
    const bit = modifierBit(part, platform);
    if (!bit) throw new Error(`Unknown modifier "${part}". Use ctrl, alt, shift, meta or cmd.`);
    modifiers |= bit;
  }
  return modifiers;
}

/** Parse one key or combination, e.g. "Enter", "shift+Tab", "cmd+a", "+". */
export function parseKey(combination, platform = process.platform) {
  // A final plus sign is the key itself: "+" or "ctrl++".
  const plus = combination === "+" || combination.endsWith("++");
  const parts = (plus ? combination.slice(0, -1) : combination).split("+").filter(Boolean);
  const name = plus ? "+" : parts.pop();
  let modifiers = 0;
  for (const part of parts) {
    const bit = modifierBit(part, platform);
    if (!bit) throw new Error(`Unknown modifier "${part}" in "${combination}".`);
    modifiers |= bit;
  }
  if (name === undefined) throw new Error("A key name is required.");
  const alone = modifierBit(name, platform);
  if (alone) {
    const { bit, ...key } = MODIFIER_KEYS.find((item) => item.bit === alone);
    return { ...key, modifiers: modifiers | bit };
  }
  const shortcut = Boolean(modifiers & ~8);
  const complete = (event) => {
    const command = platform === "darwin" ? MAC_COMMANDS[`${modifiers}:${event.code}`] : undefined;
    return { ...event, modifiers, ...(command ? { commands: [command] } : {}) };
  };
  if ([...name].length === 1) {
    const known = CHARACTERS.get(name);
    // Letters outside the US layout have no key code, only their character.
    if (!known) return complete({ key: name, code: "", windowsVirtualKeyCode: 0, text: shortcut ? undefined : name });
    // "cmd+A" is written for the A key, not for Shift.
    const key = shortcut && !(modifiers & 8) && /[A-Z]/.test(name) ? known.plain : modifiers & 8 ? known.shifted : name;
    return complete({ key, code: known.code, windowsVirtualKeyCode: known.vk, text: shortcut ? undefined : key });
  }
  const normalized = name.toLowerCase().replace(/[\s_-]/g, "");
  const found = NAMED[ALIASES[normalized] || normalized];
  if (!found) throw new Error(`Unknown key "${name}". Use names such as Enter, Tab, Escape, Backspace, ArrowDown, PageDown or one character.`);
  const [key, vk, text, code] = found;
  return complete({ key, code: code || key, windowsVirtualKeyCode: vk, text: shortcut ? undefined : text });
}

/** Parse the whole request before sending anything, so an unknown name sends nothing. */
export function parseKeys(text, platform = process.platform) {
  const names = text.trim() ? text.trim().split(/\s+/) : text ? ["space"] : [];
  if (!names.length) throw new Error("A key name is required.");
  return names.map((name) => parseKey(name, platform));
}

/** CDP parameters: modifier presses, the key itself, then every release in reverse order. */
export function keyEvents(parsed) {
  const { text, commands, ...key } = parsed;
  const held = MODIFIER_KEYS.filter((item) => parsed.modifiers & item.bit && item.key !== parsed.key);
  const press = [], release = [];
  let active = 0;
  for (const { bit, ...modifier } of held) {
    active |= bit;
    press.push({ type: "rawKeyDown", ...modifier, modifiers: active });
    release.unshift({ type: "keyUp", ...modifier, modifiers: active & ~bit });
  }
  // rawKeyDown never produces a character; keyDown with text also sends it.
  press.push({ type: text ? "keyDown" : "rawKeyDown", ...key, ...(text ? { text, unmodifiedText: text } : {}), ...(commands ? { commands } : {}) });
  release.unshift({ type: "keyUp", ...key });
  return { press, release };
}
