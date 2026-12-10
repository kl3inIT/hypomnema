import AppKit

/// The app's main menu: without an Edit menu, Command-C and Command-V do nothing in the web view.
enum MainMenu {
    @MainActor
    static func make(target: AppDelegate) -> NSMenu {
        let menu = NSMenu()

        let app = NSMenu(title: "Hypomnema")
        app.addItem(
            withTitle: "About Hypomnema", action: #selector(AppDelegate.openAbout(_:)), keyEquivalent: ""
        ).target = target
        app.addItem(
            withTitle: "Check for Updates…", action: #selector(AppDelegate.checkForUpdates(_:)),
            keyEquivalent: ""
        ).target = target
        app.addItem(
            withTitle: "Connection…", action: #selector(AppDelegate.openConnection(_:)),
            keyEquivalent: ","
        ).target = target
        app.addItem(
            withTitle: "GitHub App…", action: #selector(AppDelegate.openGitHubApp(_:)), keyEquivalent: ""
        ).target = target
        app.addItem(.separator())
        app.addItem(withTitle: "Hide Hypomnema", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        app.addItem(withTitle: "Quit Hypomnema", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        add(app, to: menu)

        let edit = NSMenu(title: "Edit")
        edit.addItem(withTitle: "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        edit.addItem(withTitle: "Redo", action: Selector(("redo:")), keyEquivalent: "Z")
        edit.addItem(.separator())
        edit.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        edit.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        edit.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        edit.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        add(edit, to: menu)

        let view = NSMenu(title: "View")
        view.addItem(withTitle: "Reload", action: #selector(AppDelegate.reload(_:)), keyEquivalent: "r").target = target
        add(view, to: menu)

        let window = NSMenu(title: "Window")
        window.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        window.addItem(withTitle: "Close", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        add(window, to: menu)
        NSApp.windowsMenu = window

        return menu
    }

    private static func add(_ submenu: NSMenu, to menu: NSMenu) {
        let item = NSMenuItem(title: submenu.title, action: nil, keyEquivalent: "")
        item.submenu = submenu
        menu.addItem(item)
    }
}
