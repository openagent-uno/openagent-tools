import AppKit
import Foundation

// Owned window for background-control checks. It is an accessory app that never
// activates, orders its windows to the back and never becomes the front app.
// It reads no user data and reports only its own state.
final class Surface: NSView {
    var clicks: [[Double]] = []
    var rightClicks = 0
    var drags = 0
    var scroll = 0.0
    override var acceptsFirstResponder: Bool { true }
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
    private func point(_ event: NSEvent) -> [Double] {
        let value = convert(event.locationInWindow, from: nil)
        return [Double(value.x), Double(value.y), Double(event.clickCount)]
    }
    override func mouseDown(with event: NSEvent) { clicks.append(point(event)) }
    override func rightMouseDown(with event: NSEvent) { rightClicks += 1 }
    override func mouseDragged(with event: NSEvent) { drags += 1 }
    override func scrollWheel(with event: NSEvent) { scroll += Double(event.scrollingDeltaY) }
}

// Browser-style AX captions can differ from the title in the window list.
final class FixtureWindow: NSWindow {
    var decorated = false
    override func accessibilityTitle() -> String? {
        decorated ? title + " - " + ProcessInfo.processInfo.processName : super.accessibilityTitle()
    }
}

final class Background: NSObject, NSApplicationDelegate, NSTableViewDataSource {
    let title: String, output: URL, control: URL
    var window: FixtureWindow!, twin: FixtureWindow!
    let field = NSTextField(frame: NSRect(x: 20, y: 380, width: 260, height: 24))
    let twinField = NSTextField(frame: NSRect(x: 20, y: 60, width: 260, height: 24))
    let name = NSTextField(labelWithString: "Recipient")
    let secure = NSSecureTextField(frame: NSRect(x: 20, y: 350, width: 260, height: 24))
    let notes = NSTextView(frame: NSRect(x: 0, y: 0, width: 260, height: 70))
    let status = NSTextField(labelWithString: "Idle")
    let check = NSButton(checkboxWithTitle: "Remember me", target: nil, action: nil)
    let popup = NSPopUpButton(frame: NSRect(x: 20, y: 210, width: 160, height: 26))
    let slider = NSSlider(value: 10, minValue: 0, maxValue: 100, target: nil, action: nil)
    let table = NSTableView()
    let tableScroll = NSScrollView(frame: NSRect(x: 300, y: 200, width: 200, height: 200))
    let surface = Surface(frame: NSRect(x: 300, y: 20, width: 200, height: 160))
    var clicks = 0, twinClicks = 0, menuCount = 0, keys: [String] = [], activations = 0, lastCommand = ""
    var timer: Timer?
    init(title: String, output: URL, control: URL) { self.title = title; self.output = output; self.control = control }

    func numberOfRows(in tableView: NSTableView) -> Int { 500 }
    func tableView(_ tableView: NSTableView, objectValueFor column: NSTableColumn?, row: Int) -> Any? { "Row \(row)" }

    func applicationDidFinishLaunching(_ notification: Notification) {
        let menu = NSMenu(), item = NSMenuItem(), sub = NSMenu(title: "Fixture")
        let count = NSMenuItem(title: "Count", action: #selector(counted), keyEquivalent: "k")
        count.target = self
        sub.addItem(count); item.submenu = sub; menu.addItem(item)
        let editItem = NSMenuItem(), edit = NSMenu(title: "Edit")
        edit.addItem(NSMenuItem(title: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a"))
        editItem.submenu = edit; menu.addItem(editItem)
        NSApp.mainMenu = menu
        window = make(title)
        let content = window.contentView!
        name.frame = NSRect(x: 20, y: 408, width: 200, height: 18)
        field.stringValue = "first"
        field.setAccessibilityLabel("Recipient")
        secure.stringValue = "secret-must-not-appear"
        secure.setAccessibilityLabel("Password")
        notes.string = "note"; notes.setAccessibilityLabel("Notes")
        let notesScroll = NSScrollView(frame: NSRect(x: 20, y: 270, width: 260, height: 70)); notesScroll.documentView = notes
        check.frame = NSRect(x: 20, y: 240, width: 200, height: 20)
        popup.addItems(withTitles: ["Low", "Normal", "High"]); popup.setAccessibilityLabel("Priority")
        slider.frame = NSRect(x: 20, y: 180, width: 200, height: 20); slider.setAccessibilityLabel("Volume")
        let apply = NSButton(title: "Apply", target: self, action: #selector(applied)); apply.frame = NSRect(x: 20, y: 130, width: 100, height: 30)
        let off = NSButton(title: "Unavailable", target: self, action: #selector(applied)); off.frame = NSRect(x: 130, y: 130, width: 120, height: 30); off.isEnabled = false
        let later = NSButton(title: "Later", target: self, action: #selector(delayed)); later.frame = NSRect(x: 20, y: 95, width: 100, height: 30)
        status.frame = NSRect(x: 20, y: 60, width: 240, height: 20)
        let column = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("name")); column.width = 180
        table.addTableColumn(column); table.dataSource = self; table.headerView = nil; table.setAccessibilityLabel("Files")
        tableScroll.documentView = table; tableScroll.hasVerticalScroller = true
        surface.setAccessibilityElement(true); surface.setAccessibilityRole(.group); surface.setAccessibilityLabel("Canvas")
        for view in [name, field, secure, notesScroll, check, popup, slider, apply, off, later, status, tableScroll, surface] as [NSView] { content.addSubview(view) }
        window.makeFirstResponder(field)
        if ProcessInfo.processInfo.environment["OA_FIXTURE_TWIN"] == "1" {
            twin = make(title)
            let button = NSButton(title: "Twin", target: self, action: #selector(twinned)); button.frame = NSRect(x: 20, y: 20, width: 100, height: 30)
            twin.contentView!.addSubview(button)
            twinField.setAccessibilityLabel("Twin field")
            twin.contentView!.addSubview(twinField)
        }
        NSEvent.addLocalMonitorForEvents(matching: [.keyDown]) { [weak self] event in
            self?.keys.append("\(event.keyCode):\(event.modifierFlags.intersection(.deviceIndependentFlagsMask).rawValue):\(event.characters ?? "")"); return event
        }
        timer = Timer.scheduledTimer(withTimeInterval: 0.05, repeats: true) { [weak self] _ in self?.tick() }
        // An owned fixture never outlives its test.
        Timer.scheduledTimer(withTimeInterval: 120, repeats: false) { _ in NSApp.terminate(nil) }
        tick()
    }
    func make(_ title: String) -> FixtureWindow {
        let value = FixtureWindow(contentRect: NSRect(x: 60, y: 120, width: 520, height: 440), styleMask: [.titled, .closable], backing: .buffered, defer: false)
        value.title = title; value.isReleasedWhenClosed = false; value.orderBack(nil); return value
    }
    func applicationDidBecomeActive(_ notification: Notification) { activations += 1 }
    @objc func applied() { clicks += 1; status.stringValue = "Applied \(clicks)" }
    @objc func twinned() { twinClicks += 1 }
    @objc func counted() { menuCount += 1; status.stringValue = "Counted \(menuCount)" }
    @objc func delayed() {
        status.stringValue = "Working"
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.7) { self.status.stringValue = "Saved" }
    }
    func tick() {
        // "<number> <command>": the number tells a repeated command apart.
        if let line = try? String(contentsOf: control, encoding: .utf8), line != lastCommand {
            lastCommand = line
            let command = line.split(separator: " ").last.map(String.init) ?? ""
            if command == "quit" { NSApp.terminate(nil) }
            if command == "decorate" {
                window.decorated = true
                twin?.decorated = true
                twin?.title = title + " twin"
            }
            if command == "move" {
                // Every move goes to a new place and changes the title.
                let first = window.frame.origin.x != 90
                window.setFrameOrigin(first ? NSPoint(x: 90, y: 150) : NSPoint(x: 150, y: 200)); window.title = title + (first ? " moved" : " moved again")
            }
            if command == "external-edit" { field.stringValue = "typed by someone else" }
            // Reorders only the two owned windows, relative to each other.
            if command == "swap" { twin?.order(.above, relativeTo: window.windowNumber) }
            if command == "block" { Thread.sleep(forTimeInterval: 2) }
        }
        let state: [String: Any] = ["pid": ProcessInfo.processInfo.processIdentifier, "window": window.windowNumber, "origin": [window.frame.origin.x, window.frame.origin.y], "twin": twin?.windowNumber ?? 0,
            "password_length": secure.stringValue.count, "field": field.currentEditor()?.string ?? field.stringValue, "twin_field": twinField.currentEditor()?.string ?? twinField.stringValue, "notes": notes.string, "checked": check.state == .on, "popup": popup.titleOfSelectedItem ?? "",
            "slider": slider.doubleValue, "clicks": clicks, "twin_clicks": twinClicks, "menu": menuCount, "keys": keys, "status": status.stringValue,
            "selected_row": table.selectedRow, "table_y": Double(tableScroll.contentView.bounds.origin.y), "surface_clicks": surface.clicks,
            "surface_right": surface.rightClicks, "surface_drags": surface.drags, "surface_scroll": surface.scroll,
            "active": NSApp.isActive, "activations": activations, "key_window": window.isKeyWindow, "order": NSApp.orderedWindows.map { $0.windowNumber }]
        if let data = try? JSONSerialization.data(withJSONObject: state, options: [.sortedKeys]) { try? data.write(to: output, options: .atomic) }
    }
}
guard CommandLine.arguments.count == 4 else { fatalError("usage: fixture title output.json control.txt") }
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let fixture = Background(title: CommandLine.arguments[1], output: URL(fileURLWithPath: CommandLine.arguments[2]), control: URL(fileURLWithPath: CommandLine.arguments[3]))
app.delegate = fixture
app.run()
