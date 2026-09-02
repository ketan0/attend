import AppKit
import Foundation

struct WatchConfig {
    let daemonURL: URL

    static func parse(_ argv: [String]) -> WatchConfig {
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
        return WatchConfig(daemonURL: url)
    }
}

final class ActivationWatcher: NSObject {
    let config: WatchConfig
    let session: URLSession

    init(config: WatchConfig) {
        self.config = config
        let sessionConfig = URLSessionConfiguration.ephemeral
        sessionConfig.timeoutIntervalForRequest = 1.0
        sessionConfig.timeoutIntervalForResource = 1.0
        self.session = URLSession(configuration: sessionConfig)
    }

    func start() {
        NSWorkspace.shared.notificationCenter.addObserver(
            self,
            selector: #selector(appActivated(_:)),
            name: NSWorkspace.didActivateApplicationNotification,
            object: nil
        )
        pokeSoon()
    }

    @objc func appActivated(_ notification: Notification) {
        pokeSoon()
    }

    func pokeSoon() {
        postEnforce(after: 0.05)
        postEnforce(after: 0.30)
    }

    func postEnforce(after delay: TimeInterval) {
        DispatchQueue.main.asyncAfter(deadline: .now() + delay) {
            guard let url = URL(string: "/v1/enforce", relativeTo: self.config.daemonURL)?.absoluteURL else {
                return
            }
            var req = URLRequest(url: url)
            req.httpMethod = "POST"
            self.session.dataTask(with: req).resume()
        }
    }
}

let config = WatchConfig.parse(CommandLine.arguments)
let watcher = ActivationWatcher(config: config)
watcher.start()
RunLoop.main.run()
