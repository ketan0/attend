// AttendFriction — minimal SwiftUI friction screen.
//
// Spawned by attendd when a friction rule fires. Reads its configuration from
// CLI args (or stdin JSON), presents the challenge, and POSTs the outcome
// back to the daemon at http://127.0.0.1:7723/v1/friction/result.
//
// Usage:
//   AttendFriction --level intent --target reddit.com [--challenge-id <id>]
//   AttendFriction --level timer  --target Slack --timer-seconds 30
//
// Build:
//   swiftc -O -framework SwiftUI -framework AppKit \
//       swift/AttendFriction/main.swift \
//       -o ~/.local/bin/AttendFriction

import SwiftUI
import AppKit
import Foundation

// MARK: - Config

struct FrictionConfig {
    enum Level: String { case timer, intent, phrase, math, breath }

    let level: Level
    let target: String
    let timerSeconds: Int
    let phrase: String
    let challengeID: String
    let daemonURL: String

    static func parse(_ argv: [String]) -> FrictionConfig {
        var args: [String: String] = [:]
        var i = 1
        while i < argv.count {
            let key = argv[i]
            guard key.hasPrefix("--"), i + 1 < argv.count else { i += 1; continue }
            args[key] = argv[i + 1]
            i += 2
        }
        let levelStr = args["--level"] ?? "intent"
        return FrictionConfig(
            level: Level(rawValue: levelStr) ?? .intent,
            target: args["--target"] ?? "(unknown)",
            timerSeconds: Int(args["--timer-seconds"] ?? "10") ?? 10,
            phrase: args["--phrase"] ?? "",
            challengeID: args["--challenge-id"] ?? "",
            daemonURL: args["--daemon-url"] ?? "http://127.0.0.1:7723"
        )
    }
}

// MARK: - Result reporting

func reportResult(_ cfg: FrictionConfig, passed: Bool, intent: String?) {
    guard let url = URL(string: "\(cfg.daemonURL)/v1/friction/result") else { return }
    var req = URLRequest(url: url)
    req.httpMethod = "POST"
    req.setValue("application/json", forHTTPHeaderField: "Content-Type")
    let body: [String: Any] = [
        "challenge_id": cfg.challengeID,
        "target": cfg.target,
        "passed": passed,
        "intent": intent ?? "",
    ]
    req.httpBody = try? JSONSerialization.data(withJSONObject: body)

    let sem = DispatchSemaphore(value: 0)
    URLSession.shared.dataTask(with: req) { _, _, _ in sem.signal() }.resume()
    _ = sem.wait(timeout: .now() + .seconds(2))
}

// MARK: - Views

struct ChallengeView: View {
    let cfg: FrictionConfig
    let onClose: (Bool, String?) -> Void

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()
            VStack(spacing: 24) {
                Text("attend").font(.system(size: 14, weight: .medium)).foregroundColor(.gray)
                Text(cfg.target).font(.system(size: 32, weight: .semibold)).foregroundColor(.white)

                switch cfg.level {
                case .timer:
                    TimerChallenge(seconds: cfg.timerSeconds) { onClose(true, nil) }
                case .intent:
                    IntentChallenge(target: cfg.target) { intent in
                        onClose(true, intent)
                    }
                case .phrase:
                    PhraseChallenge(phrase: cfg.phrase) { onClose(true, nil) }
                case .math:
                    MathChallenge { onClose(true, nil) }
                case .breath:
                    TimerChallenge(seconds: cfg.timerSeconds) { onClose(true, nil) } // placeholder
                }

                Button("cancel — go back") { onClose(false, nil) }
                    .keyboardShortcut(.escape)
                    .buttonStyle(.plain)
                    .foregroundColor(.gray)
            }
            .padding(48)
            .frame(maxWidth: 600)
        }
        // The screen is always black, so controls must use dark styling even
        // when the system appearance is Light.
        .preferredColorScheme(.dark)
    }
}

struct TimerChallenge: View {
    let seconds: Int
    let onPass: () -> Void
    @State private var remaining: Int

    init(seconds: Int, onPass: @escaping () -> Void) {
        self.seconds = seconds
        self.onPass = onPass
        _remaining = State(initialValue: seconds)
    }

    var body: some View {
        VStack(spacing: 16) {
            Text("\(remaining)").font(.system(size: 96, weight: .bold)).foregroundColor(.white)
            Text("Wait, then proceed.").foregroundColor(.gray)
        }
        .onAppear {
            Timer.scheduledTimer(withTimeInterval: 1.0, repeats: true) { t in
                remaining -= 1
                if remaining <= 0 { t.invalidate(); onPass() }
            }
        }
    }
}

// MARK: - Intent validation (TypeSafe Jev)

/// Resolves TYPESAFE_API_KEY. attendd launches this helper from a root
/// LaunchDaemon via `sudo -u`, so the user's shell environment is not
/// inherited; fall back to sourcing the secrets file in a non-interactive zsh.
/// The file is $ATTEND_SECRETS_FILE, or ~/monorepo/dotfiles/.secrets by default.
func resolveTypeSafeKey() -> String? {
    let env = ProcessInfo.processInfo.environment
    if let key = env["TYPESAFE_API_KEY"], !key.isEmpty { return key }

    let secrets = env["ATTEND_SECRETS_FILE"]
        ?? (NSHomeDirectory() as NSString).appendingPathComponent("monorepo/dotfiles/.secrets")
    guard FileManager.default.fileExists(atPath: secrets) else { return nil }

    let proc = Process()
    proc.executableURL = URL(fileURLWithPath: "/bin/zsh")
    proc.arguments = ["-c", "source \"$1\" >/dev/null 2>&1; printf %s \"$TYPESAFE_API_KEY\"", "zsh", secrets]
    let out = Pipe()
    proc.standardOutput = out
    proc.standardError = FileHandle.nullDevice
    do { try proc.run() } catch { return nil }
    let data = out.fileHandleForReading.readDataToEndOfFile()
    proc.waitUntilExit()
    let key = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
    return key.isEmpty ? nil : key
}

enum IntentVerdict {
    case coherent(Double)
    case incoherent(Double)
    case unavailable(String) // no key / network / API error: fail open
}

/// Asks Jev whether `reason` is a coherent reason to open `target`.
func validateIntent(reason: String, target: String, key: String?) async -> IntentVerdict {
    guard let key else { return .unavailable("no TYPESAFE_API_KEY") }
    guard let url = URL(string: "https://api.typesafe.ai/v1/systemone") else {
        return .unavailable("bad URL")
    }
    var req = URLRequest(url: url, timeoutInterval: 6)
    req.httpMethod = "POST"
    req.setValue("application/json", forHTTPHeaderField: "Content-Type")
    req.setValue("Bearer \(key)", forHTTPHeaderField: "Authorization")
    let body: [String: Any] = [
        "model": "jev-latest",
        "state": reason,
        "questions": [
            "coherent": [
                "type": "noul",
                "instructions": "Is this a coherent reason to open the \(target) app/website?",
            ],
        ],
    ]
    req.httpBody = try? JSONSerialization.data(withJSONObject: body)

    do {
        let (data, resp) = try await URLSession.shared.data(for: req)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard status == 200 else { return .unavailable("HTTP \(status)") }
        guard
            let json = try JSONSerialization.jsonObject(with: data) as? [String: Any],
            let answers = json["answers"] as? [String: Any],
            let coherent = answers["coherent"] as? [String: Any],
            let p = (coherent["noul"] as? NSNumber)?.doubleValue
        else { return .unavailable("unexpected response") }
        return p >= intentThreshold ? .coherent(p) : .incoherent(p)
    } catch {
        return .unavailable(error.localizedDescription)
    }
}

let intentThreshold = 0.5

/// Horizontal "nope" shake, as on a rejected password field. Animate
/// `shakes` up by 1 to play one shake.
struct Shake: GeometryEffect {
    var shakes: CGFloat
    var animatableData: CGFloat {
        get { shakes }
        set { shakes = newValue }
    }
    func effectValue(size: CGSize) -> ProjectionTransform {
        ProjectionTransform(CGAffineTransform(translationX: 8 * sin(shakes * .pi * 6), y: 0))
    }
}

struct IntentChallenge: View {
    let target: String
    let onPass: (String) -> Void
    @State private var text: String = ""
    @State private var checking = false
    @State private var shakes: CGFloat = 0
    @State private var apiKey: String? = nil
    @State private var keyLoaded = false

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Why are you opening \(target)?").foregroundColor(.white)
            TextEditor(text: $text)
                .frame(height: 120)
                .padding(8)
                .background(Color.white.opacity(0.05))
                .foregroundColor(.white)
                .disabled(checking)
            HStack {
                Spacer()
                if checking { ProgressView().controlSize(.small) }
                Button(checking ? "Checking…" : "Proceed") { submit() }
                    .keyboardShortcut(.return, modifiers: .command)
                    .disabled(checking || text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .modifier(Shake(shakes: shakes))
            }
        }
        .task {
            // Resolve the key off the main thread while the user types.
            apiKey = await Task.detached { resolveTypeSafeKey() }.value
            keyLoaded = true
        }
    }

    func submit() {
        let reason = text.trimmingCharacters(in: .whitespacesAndNewlines)
        checking = true
        Task {
            if !keyLoaded {
                apiKey = await Task.detached { resolveTypeSafeKey() }.value
                keyLoaded = true
            }
            let verdict = await validateIntent(reason: reason, target: target, key: apiKey)
            checking = false
            switch verdict {
            case .coherent:
                onPass(reason)
            case .incoherent:
                withAnimation(.linear(duration: 0.4)) { shakes += 1 }
            case .unavailable(let why):
                // Never lock the user out because the validator is down.
                FileHandle.standardError.write("attend: intent check unavailable (\(why)); allowing\n".data(using: .utf8)!)
                onPass(reason)
            }
        }
    }
}

struct PhraseChallenge: View {
    let phrase: String
    let onPass: () -> Void
    @State private var typed: String = ""

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Type this phrase to proceed:").foregroundColor(.gray)
            Text(phrase).font(.system(.body, design: .monospaced)).foregroundColor(.white)
            TextField("type here", text: $typed)
                .textFieldStyle(.roundedBorder)
            HStack {
                Spacer()
                Button("Proceed") { onPass() }.disabled(typed != phrase)
            }
        }
    }
}

struct MathChallenge: View {
    let onPass: () -> Void
    @State private var a: Int = Int.random(in: 12...49)
    @State private var b: Int = Int.random(in: 12...49)
    @State private var typed: String = ""

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("\(a) × \(b) = ?").foregroundColor(.white).font(.title)
            TextField("answer", text: $typed)
                .textFieldStyle(.roundedBorder)
                .frame(width: 200)
            HStack {
                Spacer()
                Button("Proceed") { onPass() }
                    .disabled(Int(typed) != a * b)
            }
        }
    }
}

// MARK: - App

func targetWindowRect(target: String) -> CGRect? {
    guard let list = CGWindowListCopyWindowInfo(
        [.optionOnScreenOnly, .excludeDesktopElements],
        kCGNullWindowID
    ) as? [[String: Any]] else {
        return nil
    }

    return list.compactMap { info -> CGRect? in
        guard
            let owner = info[kCGWindowOwnerName as String] as? String,
            owner == target,
            let layer = info[kCGWindowLayer as String] as? Int,
            layer == 0,
            let bounds = info[kCGWindowBounds as String] as? [String: Any],
            let x = bounds["X"] as? CGFloat,
            let y = bounds["Y"] as? CGFloat,
            let width = bounds["Width"] as? CGFloat,
            let height = bounds["Height"] as? CGFloat,
            width > 80,
            height > 80
        else {
            return nil
        }
        return CGRect(x: x, y: y, width: width, height: height)
    }
    .max { a, b in
        a.width * a.height < b.width * b.height
    }
}

func appKitRect(fromCGWindowRect rect: CGRect) -> NSRect {
    let primaryMaxY = NSScreen.screens.first { $0.frame.origin == .zero }?.frame.maxY
        ?? NSScreen.main?.frame.maxY
        ?? rect.maxY
    return NSRect(
        x: rect.minX,
        y: primaryMaxY - rect.minY - rect.height,
        width: rect.width,
        height: rect.height
    )
}

func targetOverlayRect(target: String) -> NSRect? {
    if let rect = targetWindowRect(target: target) {
        return appKitRect(fromCGWindowRect: rect)
    }
    return nil
}

func fallbackOverlayRect() -> NSRect {
    return NSScreen.main?.frame ?? NSRect(x: 0, y: 0, width: 900, height: 700)
}

func quitTargetApp(_ target: String) {
    NSWorkspace.shared.runningApplications
        .filter { $0.localizedName == target }
        .forEach { _ = $0.terminate() }
}

// Debug: `AttendFriction --target Slack --check-intent "reason"` prints the
// Jev verdict for a reason and exits, without showing any window.
if let i = CommandLine.arguments.firstIndex(of: "--check-intent"), i + 1 < CommandLine.arguments.count {
    let reason = CommandLine.arguments[i + 1]
    let target = FrictionConfig.parse(CommandLine.arguments).target
    let sem = DispatchSemaphore(value: 0)
    Task {
        let verdict = await validateIntent(reason: reason, target: target, key: resolveTypeSafeKey())
        print(verdict)
        sem.signal()
    }
    sem.wait()
    exit(0)
}

let cfg = FrictionConfig.parse(CommandLine.arguments)

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate

class AppDelegate: NSObject, NSApplicationDelegate {
    var window: NSWindow!
    var frameTimer: Timer?
    var startupRectAttempts = 0

    func applicationDidFinishLaunching(_ notification: Notification) {
        let cancel = {
            reportResult(cfg, passed: false, intent: nil)
            quitTargetApp(cfg.target)
            NSApp.terminate(nil)
        }
        let view = ChallengeView(cfg: cfg) { passed, intent in
            reportResult(cfg, passed: passed, intent: intent)
            if !passed {
                quitTargetApp(cfg.target)
            }
            NSApp.terminate(nil)
        }
        showWhenTargetRectIsReady(view: view, cancel: cancel)
    }

    func showWhenTargetRectIsReady(view: ChallengeView, cancel: @escaping () -> Void) {
        if let rect = targetOverlayRect(target: cfg.target) {
            showWindow(view: view, cancel: cancel, initialRect: rect)
            return
        }
        if startupRectAttempts < 10 {
            startupRectAttempts += 1
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.08) {
                self.showWhenTargetRectIsReady(view: view, cancel: cancel)
            }
            return
        }
        showWindow(view: view, cancel: cancel, initialRect: fallbackOverlayRect())
    }

    func showWindow(view: ChallengeView, cancel: @escaping () -> Void, initialRect: NSRect) {
        window = OverlayWindow(
            contentRect: initialRect,
            styleMask: [.borderless],
            backing: .buffered, defer: false)
        if let overlayWindow = window as? OverlayWindow {
            overlayWindow.onEscape = cancel
        }
        window.level = .screenSaver
        window.isOpaque = true
        window.backgroundColor = .black
        window.appearance = NSAppearance(named: .darkAqua)
        window.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]
        window.contentView = NSHostingView(rootView: view)
        window.makeKeyAndOrderFront(nil)
        window.orderFrontRegardless()
        NSApp.activate(ignoringOtherApps: true)

        frameTimer = Timer.scheduledTimer(withTimeInterval: 0.25, repeats: true) { _ in
            if let rect = targetOverlayRect(target: cfg.target) {
                self.window.setFrame(rect, display: true)
            }
        }
    }
}

class OverlayWindow: NSWindow {
    var onEscape: (() -> Void)?

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { true }

    override func keyDown(with event: NSEvent) {
        if event.keyCode == 53 {
            onEscape?()
            return
        }
        super.keyDown(with: event)
    }
}

app.setActivationPolicy(.regular)
app.run()
