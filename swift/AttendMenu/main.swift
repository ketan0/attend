import AppKit
import Foundation

struct MenuConfig {
    let daemonURL: URL

    static func parse(_ argv: [String]) -> MenuConfig {
        var args: [String: String] = [:]
        var i = 1
        while i < argv.count {
            let key = argv[i]
            guard key.hasPrefix("--"), i + 1 < argv.count else {
                i += 1
                continue
            }
            args[key] = argv[i + 1]
            i += 2
        }
        let url = URL(string: args["--daemon-url"] ?? "http://127.0.0.1:7723")
            ?? URL(string: "http://127.0.0.1:7723")!
        return MenuConfig(daemonURL: url)
    }
}

struct StatusResponse: Decodable {
    let paused: Bool
    let focuses: [Focus]
    let activeFocuses: [String]

    enum CodingKeys: String, CodingKey {
        case paused
        case focuses
        case activeFocuses = "active_focuses"
    }
}

struct Focus: Decodable {
    let id: String
    let name: String
    let activeUntil: Date?

    enum CodingKeys: String, CodingKey {
        case id
        case name
        case activeUntil = "active_until"
    }
}

final class AttendMenu: NSObject, NSMenuDelegate {
    let config: MenuConfig
    let session: URLSession
    let decoder: JSONDecoder
    let dateFormatters: [ISO8601DateFormatter]
    let statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
    var status: StatusResponse?
    var reachable = false
    var refreshTimer: Timer?
    var titleTimer: Timer?

    let durations: [(String, String?)] = [
        ("25m", "25m"),
        ("45m", "45m"),
        ("90m", "90m"),
        ("Until stopped", nil),
    ]

    init(config: MenuConfig) {
        self.config = config
        let sessionConfig = URLSessionConfiguration.ephemeral
        sessionConfig.timeoutIntervalForRequest = 2.0
        sessionConfig.timeoutIntervalForResource = 2.0
        self.session = URLSession(configuration: sessionConfig)
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let wholeSeconds = ISO8601DateFormatter()
        wholeSeconds.formatOptions = [.withInternetDateTime]
        let formatters = [fractional, wholeSeconds]
        self.dateFormatters = formatters
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { decoder in
            let value = try decoder.singleValueContainer().decode(String.self)
            for formatter in formatters {
                if let date = formatter.date(from: value) {
                    return date
                }
            }
            throw DecodingError.dataCorrupted(
                DecodingError.Context(codingPath: decoder.codingPath, debugDescription: "invalid RFC3339 timestamp")
            )
        }
        self.decoder = decoder
        super.init()
    }

    func start() {
        configureStatusButton()
        statusItem.menu = makeMenu()
        refresh()
        refreshTimer = Timer.scheduledTimer(withTimeInterval: 20, repeats: true) { [weak self] _ in
            self?.refresh()
        }
        titleTimer = Timer.scheduledTimer(withTimeInterval: 15, repeats: true) { [weak self] _ in
            self?.updateTitle()
        }
    }

    func configureStatusButton() {
        guard let button = statusItem.button else {
            return
        }
        if let image = NSImage(systemSymbolName: "circle.lefthalf.filled", accessibilityDescription: "attend") {
            image.isTemplate = true
            button.image = image
            button.imagePosition = .imageLeft
        }
        button.title = ""
    }

    func refresh() {
        guard let url = URL(string: "/v1/status", relativeTo: config.daemonURL)?.absoluteURL else {
            return
        }
        session.dataTask(with: url) { data, response, _ in
            guard
                let http = response as? HTTPURLResponse,
                http.statusCode == 200,
                let data = data,
                let status = try? self.decoder.decode(StatusResponse.self, from: data)
            else {
                DispatchQueue.main.async {
                    self.reachable = false
                    self.status = nil
                    self.updateTitle()
                    self.statusItem.menu = self.makeMenu()
                }
                return
            }
            DispatchQueue.main.async {
                self.reachable = true
                self.status = status
                self.updateTitle()
                self.statusItem.menu = self.makeMenu()
            }
        }.resume()
    }

    func updateTitle() {
        statusItem.button?.title = menuBarTitle()
    }

    func menuBarTitle() -> String {
        guard reachable, let status = status else {
            return "!"
        }
        if status.paused {
            return "Paused"
        }
        guard let focus = displayFocus() else {
            return ""
        }
        if let remaining = remainingText(for: focus, compact: true) {
            return "\(shortName(focus.name)) \(remaining)"
        }
        return shortName(focus.name)
    }

    func makeMenu() -> NSMenu {
        let menu = NSMenu()
        menu.delegate = self

        guard reachable, let status = status else {
            menu.addItem(disabled("Daemon unreachable"))
            menu.addItem(.separator())
            menu.addItem(actionItem("Refresh", #selector(refreshAction(_:))))
            menu.addItem(.separator())
            menu.addItem(actionItem("Quit Attend Menu", #selector(quit(_:))))
            return menu
        }

        if status.paused {
            menu.addItem(disabled("Paused"))
        } else if let focus = displayFocus() {
            menu.addItem(disabled(focus.name))
            if let remaining = remainingText(for: focus, compact: false) {
                menu.addItem(disabled("\(remaining) remaining"))
            } else if focus.activeUntil == nil {
                menu.addItem(disabled("Active on schedule"))
            } else {
                menu.addItem(disabled("Active until stopped"))
            }
            if focus.activeUntil != nil {
                menu.addItem(actionItem("Stop Focus", #selector(stopFocusAction(_:)), focus.id))
            }
        } else {
            menu.addItem(disabled("No focus active"))
        }

        menu.addItem(.separator())
        let startMenu = NSMenu()
        for focus in status.focuses {
            let focusMenu = NSMenu()
            for duration in durations {
                let item = actionItem(duration.0, #selector(startFocusAction(_:)), "\(focus.id)|\(duration.1 ?? "")")
                focusMenu.addItem(item)
            }
            let item = NSMenuItem(title: focus.name, action: nil, keyEquivalent: "")
            item.submenu = focusMenu
            startMenu.addItem(item)
        }
        if status.focuses.isEmpty {
            startMenu.addItem(disabled("No saved focuses"))
        }
        let startItem = NSMenuItem(title: "Start Focus", action: nil, keyEquivalent: "")
        startItem.submenu = startMenu
        menu.addItem(startItem)

        menu.addItem(.separator())
        menu.addItem(disabled("Daemon connected"))
        menu.addItem(actionItem("Refresh", #selector(refreshAction(_:))))
        menu.addItem(.separator())
        menu.addItem(actionItem("Quit Attend Menu", #selector(quit(_:))))
        return menu
    }

    func menuWillOpen(_ menu: NSMenu) {
        refresh()
    }

    func displayFocus() -> Focus? {
        guard let status = status else {
            return nil
        }
        let active = status.focuses.filter { status.activeFocuses.contains($0.id) }
        return active.min { lhs, rhs in
            switch (lhs.activeUntil, rhs.activeUntil) {
            case let (l?, r?):
                return l < r
            case (_?, nil):
                return true
            case (nil, _?):
                return false
            case (nil, nil):
                return lhs.name < rhs.name
            }
        }
    }

    func remainingText(for focus: Focus, compact: Bool) -> String? {
        guard let until = focus.activeUntil else {
            return nil
        }
        let remaining = max(0, until.timeIntervalSinceNow)
        if remaining > 365 * 24 * 60 * 60 {
            return nil
        }
        if remaining < 10 * 60 {
            let minutes = Int(remaining) / 60
            let seconds = Int(remaining) % 60
            return String(format: "%d:%02d", minutes, seconds)
        }
        let minutes = Int(ceil(remaining / 60))
        if compact {
            return "\(minutes)m"
        }
        if minutes >= 60 {
            let hours = minutes / 60
            let mins = minutes % 60
            return mins == 0 ? "\(hours)h" : "\(hours)h \(mins)m"
        }
        return "\(minutes)m"
    }

    func shortName(_ name: String) -> String {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let firstWord = trimmed.split(separator: " ").first.map(String.init) ?? trimmed
        if firstWord.count <= 8 {
            return firstWord
        }
        let end = firstWord.index(firstWord.startIndex, offsetBy: 8)
        return String(firstWord[..<end])
    }

    func disabled(_ title: String) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        item.isEnabled = false
        return item
    }

    func actionItem(_ title: String, _ action: Selector, _ representedObject: Any? = nil) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: action, keyEquivalent: "")
        item.target = self
        item.representedObject = representedObject
        return item
    }

    @objc func refreshAction(_ sender: NSMenuItem) {
        refresh()
    }

    @objc func startFocusAction(_ sender: NSMenuItem) {
        guard let encoded = sender.representedObject as? String else {
            return
        }
        let parts = encoded.split(separator: "|", omittingEmptySubsequences: false)
        guard let id = parts.first else {
            return
        }
        let duration = parts.count > 1 ? String(parts[1]) : ""
        var body: [String: String] = [:]
        if !duration.isEmpty {
            body["for"] = duration
        }
        postJSON(path: "/v1/focuses/\(pathComponent(String(id)))/start", body: body)
    }

    @objc func stopFocusAction(_ sender: NSMenuItem) {
        guard let id = sender.representedObject as? String else {
            return
        }
        postJSON(path: "/v1/focuses/\(pathComponent(id))/stop", body: [:])
    }

    func postJSON(path: String, body: [String: String]) {
        guard let url = URL(string: path, relativeTo: config.daemonURL)?.absoluteURL else {
            return
        }
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try? JSONSerialization.data(withJSONObject: body)
        session.dataTask(with: req) { _, _, _ in
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.2) {
                self.refresh()
            }
        }.resume()
    }

    func pathComponent(_ value: String) -> String {
        value.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? value
    }

    @objc func quit(_ sender: NSMenuItem) {
        NSApp.terminate(nil)
    }
}

let config = MenuConfig.parse(CommandLine.arguments)
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let menu = AttendMenu(config: config)
menu.start()
app.run()
