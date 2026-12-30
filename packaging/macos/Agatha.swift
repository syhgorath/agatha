// Agatha.app: web kokpitini kendi penceresinde gösterir.
//
// Yanındaki agentd'yi `serve --web` ile başlatır ve yazdığı adresi açar.
// Uygulama kapanınca (çökse bile) agentd'nin stdin'i kapanır ve o da durur.
// Kokpitin kuralları agentd'dedir; bu kabuk yalnızca pencere ve menüdür.

import AppKit
import WebKit

let appName = "Agatha"

@main
@MainActor
final class App: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate {
    private var window: NSWindow!
    private var web: WKWebView!
    private var agentd: Process?
    private var stdin: Pipe?
    private var address: URL? // anahtarı da taşır; hiçbir yere yazılmaz
    private var lastLines: [String] = []
    private var quitting = false

    static func main() {
        let app = NSApplication.shared
        let delegate = App()
        app.delegate = delegate
        app.setActivationPolicy(.regular)
        withExtendedLifetime(delegate) { app.run() }
    }

    func applicationDidFinishLaunching(_: Notification) {
        buildMenu()
        web = WKWebView(frame: .zero)
        web.navigationDelegate = self
        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1280, height: 820),
                          styleMask: [.titled, .closable, .miniaturizable, .resizable], backing: .buffered, defer: false)
        window.title = appName
        window.minSize = NSSize(width: 420, height: 480)
        window.contentView = web
        window.isReleasedWhenClosed = false
        window.center()
        window.setFrameAutosaveName("kokpit")
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        Task { await start() }
    }

    // MARK: agentd

    private func start() async {
        let env = await Task.detached { shellEnvironment() }.value
        guard !quitting else { return }
        let p = Process()
        p.executableURL = Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/agentd")
        // Tarayıcı ayarları adrese bağlıdır; port sabit kalırsa son klasör hatırlanır.
        p.arguments = ["serve", "--web", "--web-addr", "127.0.0.1:\(freePort(47613))", "--until-stdin-closes"]
        p.environment = env
        p.currentDirectoryURL = FileManager.default.homeDirectoryForCurrentUser
        let input = Pipe(), output = Pipe()
        p.standardInput = input
        p.standardOutput = FileHandle.nullDevice
        p.standardError = output
        lastLines = []
        address = nil
        do {
            try p.run()
        } catch {
            stopped("agentd başlatılamadı: \(error.localizedDescription)")
            return
        }
        agentd = p
        stdin = input
        try? output.fileHandleForWriting.close()
        // Boru hep okunur; dolarsa agentd takılırdı.
        do {
            for try await line in output.fileHandleForReading.bytes.lines { received(line) }
        } catch {}
        await Task.detached { p.waitUntilExit() }.value
        agentd = nil
        if quitting {
            NSApp.reply(toApplicationShouldTerminate: true)
        } else {
            stopped(lastLines.joined(separator: "\n"))
        }
    }

    private func received(_ line: String) {
        let mark = "web kokpiti: "
        if address == nil, line.hasPrefix(mark), let url = URL(string: String(line.dropFirst(mark.count))) {
            address = url
            web.load(URLRequest(url: url))
            return
        }
        lastLines = (lastLines + [line]).suffix(4)
    }

    private func stopped(_ detail: String) {
        let a = NSAlert()
        if detail.contains("already listening") {
            a.messageText = "Agatha zaten çalışıyor"
            a.informativeText = "Terminalde ya da servis olarak çalışan bir agentd var. Onu kapatıp yeniden dene; ya da onun yazdığı kokpit adresini tarayıcıda aç."
        } else {
            a.messageText = "Agatha durdu"
            a.informativeText = String(detail.suffix(900))
        }
        a.addButton(withTitle: "Yeniden Dene")
        a.addButton(withTitle: "Çık")
        window.makeKeyAndOrderFront(nil)
        if a.runModal() == .alertFirstButtonReturn {
            Task { await start() }
        } else {
            NSApp.terminate(nil)
        }
    }

    // MARK: kapanış

    func applicationShouldTerminate(_: NSApplication) -> NSApplication.TerminateReply {
        if quitting { return .terminateLater }
        guard let p = agentd else {
            quitting = true
            return .terminateNow
        }
        Task {
            if await working() > 0, !confirmQuit() {
                NSApp.reply(toApplicationShouldTerminate: false)
                return
            }
            quitting = true
            if agentd == nil { // soru açıkken kendisi durdu
                NSApp.reply(toApplicationShouldTerminate: true)
                return
            }
            try? stdin?.fileHandleForWriting.close()
            try? await Task.sleep(for: .seconds(8))
            if p.isRunning { p.terminate() }
        }
        return .terminateLater
    }

    // working, çalışan oturum sayısıdır; öğrenilemezse 0.
    private func working() async -> Int {
        guard let address, var c = URLComponents(url: address, resolvingAgainstBaseURL: false), let key = c.fragment else { return 0 }
        c.fragment = nil
        c.path = "/api/sessions"
        var r = URLRequest(url: c.url!, timeoutInterval: 3)
        r.setValue("Bearer " + key, forHTTPHeaderField: "Authorization")
        struct List: Decodable {
            struct Session: Decodable { var live: Bool? }
            var sessions: [Session]?
        }
        guard let (data, _) = try? await URLSession(configuration: .ephemeral).data(for: r),
              let list = try? JSONDecoder().decode(List.self, from: data) else { return 0 }
        return (list.sessions ?? []).filter { $0.live == true }.count
    }

    private func confirmQuit() -> Bool {
        let a = NSAlert()
        a.messageText = "Çalışan bir oturum var"
        a.informativeText = "Çıkarsan oturum yarıda kalır. Sonra kokpitten sürdürebilirsin."
        a.addButton(withTitle: "Vazgeç")
        a.addButton(withTitle: "Yine de Çık")
        return a.runModal() == .alertSecondButtonReturn
    }

    // Pencere kapanınca oturumlar sürer; Dock simgesi pencereyi geri getirir.
    func applicationShouldTerminateAfterLastWindowClosed(_: NSApplication) -> Bool { false }

    func applicationShouldHandleReopen(_: NSApplication, hasVisibleWindows: Bool) -> Bool {
        if !hasVisibleWindows { window.makeKeyAndOrderFront(nil) }
        return true
    }

    // MARK: pencere

    // Pencerede yalnızca kokpit açılır.
    func webView(_: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        guard let url = action.request.url, let address else { return .cancel }
        if url.scheme == "http", url.host == address.host, url.port == address.port { return .allow }
        if action.navigationType == .linkActivated, url.scheme == "https" || url.scheme == "http" { NSWorkspace.shared.open(url) }
        return .cancel
    }

    func webViewWebContentProcessDidTerminate(_: WKWebView) { reload() }

    @objc private func reload() {
        if let address { web.load(URLRequest(url: address)) }
    }

    private func buildMenu() {
        let main = NSMenu()
        func menu(_ title: String, _ items: [NSMenuItem]) {
            let m = NSMenu(title: title)
            items.forEach(m.addItem)
            let top = NSMenuItem()
            top.submenu = m
            main.addItem(top)
        }
        func item(_ title: String, _ action: Selector, _ key: String = "", _ mods: NSEvent.ModifierFlags = .command) -> NSMenuItem {
            let i = NSMenuItem(title: title, action: action, keyEquivalent: key)
            i.keyEquivalentModifierMask = mods
            return i
        }
        menu(appName, [
            item("Agatha Hakkında", #selector(NSApplication.orderFrontStandardAboutPanel(_:))), .separator(),
            item("Agatha'yı Gizle", #selector(NSApplication.hide(_:)), "h"),
            item("Diğerlerini Gizle", #selector(NSApplication.hideOtherApplications(_:)), "h", [.command, .option]), .separator(),
            item("Agatha'dan Çık", #selector(NSApplication.terminate(_:)), "q"),
        ])
        let refresh = item("Yenile", #selector(reload), "r")
        refresh.target = self
        menu("Düzen", [
            item("Geri Al", Selector(("undo:")), "z"), item("Yinele", Selector(("redo:")), "z", [.command, .shift]), .separator(),
            item("Kes", #selector(NSText.cut(_:)), "x"), item("Kopyala", #selector(NSText.copy(_:)), "c"),
            item("Yapıştır", #selector(NSText.paste(_:)), "v"), item("Tümünü Seç", #selector(NSText.selectAll(_:)), "a"),
        ])
        menu("Görünüm", [refresh, item("Tam Ekran", #selector(NSWindow.toggleFullScreen(_:)), "f", [.command, .control])])
        menu("Pencere", [
            item("Küçült", #selector(NSWindow.performMiniaturize(_:)), "m"),
            item("Kapat", #selector(NSWindow.performClose(_:)), "w"),
        ])
        NSApp.mainMenu = main
    }
}

// shellEnvironment, giriş kabuğunun ortamıdır. Finder'dan açılan bir uygulama
// kabuk ayarlarını görmez: go, git ve npm bulunamaz, AGENTD_* ayarları ve API
// anahtarları eksik kalırdı.
func shellEnvironment() -> [String: String] {
    var env = ProcessInfo.processInfo.environment
    let mark = "__AGATHA_ENV__"
    let p = Process()
    p.executableURL = URL(fileURLWithPath: env["SHELL"] ?? "/bin/zsh")
    p.arguments = ["-ilc", "printf \(mark); /usr/bin/env -0"]
    p.standardInput = FileHandle.nullDevice
    p.standardError = FileHandle.nullDevice
    let out = Pipe()
    p.standardOutput = out
    if (try? p.run()) != nil {
        // Takılan bir kabuk ayarı uygulamanın açılmasını engellemez.
        let limit = DispatchWorkItem { kill(p.processIdentifier, SIGKILL) }
        DispatchQueue.global().asyncAfter(deadline: .now() + 6, execute: limit)
        let data = out.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        limit.cancel()
        if p.terminationStatus == 0, let start = data.range(of: Data(mark.utf8)) {
            for entry in data[start.upperBound...].split(separator: 0) {
                let kv = String(decoding: entry, as: UTF8.self).split(separator: "=", maxSplits: 1, omittingEmptySubsequences: false)
                if kv.count == 2, !["SHLVL", "PWD", "OLDPWD", "_"].contains(String(kv[0])) { env[String(kv[0])] = String(kv[1]) }
            }
            return env
        }
    }
    env["PATH"] = (env["PATH"] ?? "/usr/bin:/bin") + ":/opt/homebrew/bin:/usr/local/bin:/usr/local/go/bin"
    return env
}

// freePort, istenen port boşsa onu, doluysa 0'ı (sistem seçer) döner.
func freePort(_ port: UInt16) -> UInt16 {
    let fd = socket(AF_INET, SOCK_STREAM, 0)
    guard fd >= 0 else { return 0 }
    defer { close(fd) }
    var yes: Int32 = 1
    setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &yes, socklen_t(MemoryLayout<Int32>.size))
    var a = sockaddr_in()
    a.sin_family = sa_family_t(AF_INET)
    a.sin_port = port.bigEndian
    a.sin_addr.s_addr = inet_addr("127.0.0.1")
    let ok = withUnsafePointer(to: &a) {
        $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(fd, $0, socklen_t(MemoryLayout<sockaddr_in>.size)) }
    }
    return ok == 0 ? port : 0
}
