import AppKit
import CoreGraphics

guard CommandLine.arguments.count == 2,
      let pid = pid_t(CommandLine.arguments[1]),
      let app = NSRunningApplication(processIdentifier: pid) else {
    print("用法：swift scripts/verify-titlebar.swift <测试用 TermFerry 进程的 PID>")
    exit(1)
}
func bounds() -> CGRect? {
    let windows = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]] ?? []
    for window in windows where window[kCGWindowOwnerPID as String] as? pid_t == pid && window[kCGWindowLayer as String] as? Int == 0 {
        if let raw = window[kCGWindowBounds as String] as? NSDictionary,
           let frame = CGRect(dictionaryRepresentation: raw as CFDictionary), frame.width >= 1000 {
            return frame
        }
    }
    return nil
}
func mouse(_ type: CGEventType, _ point: CGPoint, _ count: Int) {
    let event = CGEvent(mouseEventSource: nil, mouseType: type, mouseCursorPosition: point, mouseButton: .left)!
    event.setIntegerValueField(.mouseEventClickState, value: Int64(count))
    event.post(tap: .cghidEventTap)
}
func doubleClick(_ point: CGPoint) {
    for count in 1...2 {
        mouse(.leftMouseDown, point, count)
        mouse(.leftMouseUp, point, count)
        Thread.sleep(forTimeInterval: 0.08)
    }
    Thread.sleep(forTimeInterval: 0.65)
}
func require(_ condition: Bool, _ message: String) {
    if !condition { print("FAIL: \(message)"); exit(1) }
}
for _ in 0..<50 {
    if bounds() != nil { break }
    Thread.sleep(forTimeInterval: 0.1)
}
require(CGPreflightPostEventAccess(), "event permission")
app.activate()
Thread.sleep(forTimeInterval: 0.4)
guard let initial = bounds() else {
    print("FAIL: 找不到 TermFerry 窗口")
    exit(1)
}
let screen = NSScreen.screens.first!
let visible = screen.visibleFrame
let expected = CGRect(x: visible.minX, y: screen.frame.maxY - visible.maxY, width: visible.width, height: visible.height)
print("initial \(initial), usable \(expected)")
let originalMouse = CGEvent(source: nil)!.location
defer { CGWarpMouseCursorPosition(originalMouse) }
let start = CGPoint(x: initial.midX, y: initial.minY + 13)
let end = CGPoint(x: start.x + 30, y: start.y + 18)
mouse(.leftMouseDown, start, 1)
for step in 1...5 {
    mouse(.leftMouseDragged, CGPoint(x: start.x + CGFloat(step) * 6, y: start.y + CGFloat(step) * 3.6), 1)
    Thread.sleep(forTimeInterval: 0.05)
}
mouse(.leftMouseUp, end, 1)
Thread.sleep(forTimeInterval: 0.6)
let moved = bounds()!
require(moved.origin != initial.origin && moved.size == initial.size, "title drag did not move the window")
doubleClick(CGPoint(x: moved.midX, y: moved.minY + 13))
let enlarged = bounds()!
print("maximized \(enlarged)")
require(enlarged.equalTo(expected), "window did not fill the usable area")
doubleClick(CGPoint(x: enlarged.midX, y: enlarged.minY + 13))
let restored = bounds()!
print("restored \(restored)")
require(restored.equalTo(moved), "window did not restore")
let contentPoint = CGPoint(x: restored.midX, y: restored.minY + 180)
doubleClick(contentPoint)
require(bounds()!.equalTo(restored), "content double-click changed window")
print("PASS native title bar drag, zoom and restore")
