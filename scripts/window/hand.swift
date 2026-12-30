// A robot hand for the Mac: finds things in UndoBox's window by the name a
// screen reader would say, and uses the real mouse and keyboard on them.
import AppKit
import ApplicationServices
let a = CommandLine.arguments
func get(_ e: AXUIElement, _ k: String) -> CFTypeRef? { var v: CFTypeRef?; return AXUIElementCopyAttributeValue(e, k as CFString, &v) == .success ? v : nil }
func names(_ e: AXUIElement) -> [String] { ["AXTitle", "AXDescription", "AXValue", "AXHelp"].compactMap { get(e, $0) as? String }.filter { !$0.isEmpty } }
func role(_ e: AXUIElement) -> String { get(e, "AXRole") as? String ?? "" }
func rect(_ e: AXUIElement) -> CGRect {
  var p = CGPoint.zero, s = CGSize.zero
  if let v = get(e, "AXPosition") { AXValueGetValue(v as! AXValue, .cgPoint, &p) }
  if let v = get(e, "AXSize") { AXValueGetValue(v as! AXValue, .cgSize, &s) }
  return CGRect(origin: p, size: s)
}
func walk(_ e: AXUIElement, _ depth: Int = 0, _ f: (AXUIElement) -> Bool) -> Bool {
  if f(e) { return true }
  if depth > 40 || role(e) == "AXMenuBar" { return false }
  for c in get(e, "AXChildren") as? [AXUIElement] ?? [] where walk(c, depth + 1, f) { return true }
  return false
}
func apps() -> [AXUIElement] { NSWorkspace.shared.runningApplications.filter { $0.bundleIdentifier == "io.undobox.app" }.map { AXUIElementCreateApplication($0.processIdentifier) } }
let press: Set<String> = ["AXButton", "AXCheckBox", "AXRadioButton", "AXPopUpButton"]
func find(_ name: String, _ only: Bool) -> AXUIElement? {
  let re = try! NSRegularExpression(pattern: "^" + NSRegularExpression.escapedPattern(for: name).replacingOccurrences(of: "\\*", with: ".*") + "$", options: .dotMatchesLineSeparators)
  var hit: AXUIElement?
  for p in apps() where walk(p, 0, { e in
    if only && !press.contains(role(e)) { return false }
    // A checkbox may carry its name in a label element instead.
    var n = names(e)
    if let t = get(e, "AXTitleUIElement") { n += names(t as! AXUIElement) }
    if n.contains(where: { re.firstMatch(in: $0, range: NSRange($0.startIndex..., in: $0)) != nil }) && rect(e).width > 0 { hit = e; return true }
    return false
  }) { return hit }
  return nil
}
func click(_ p: CGPoint) {
  for t in [CGEventType.mouseMoved, .leftMouseDown, .leftMouseUp] {
    CGEvent(mouseEventSource: nil, mouseType: t, mouseCursorPosition: p, mouseButton: .left)!.post(tap: .cghidEventTap)
    usleep(90_000)
  }
  usleep(300_000)
}
func key(_ k: CGKeyCode, _ f: CGEventFlags = []) {
  for d in [true, false] { let e = CGEvent(keyboardEventSource: nil, virtualKey: k, keyDown: d)!; e.flags = f; e.post(tap: .cghidEventTap); usleep(60_000) }
}
let until = Date().addingTimeInterval(a.count > 3 ? Double(a[3])! : 25)
switch a[1] {
case "tree":
  print("trusted:", AXIsProcessTrusted(), "apps:", apps().count)
  for p in apps() { _ = walk(p, 0) { e in print(role(e), "|", names(e).joined(separator: " / "), "|", rect(e)); return false } }
case "wait", "click":
  while true {
    if let e = find(a[2], a[1] == "click"), a[1] == "wait" || get(e, "AXEnabled") as? Bool ?? true {
      if a[1] == "wait" { exit(0) }
      let r = rect(e); usleep(250_000)
      if rect(e) != r { continue }
      click(CGPoint(x: r.midX, y: r.midY)); exit(0)
    }
    if Date() > until { FileHandle.standardError.write("not found: \(a[2])\n".data(using: .utf8)!); exit(1) }
    usleep(300_000)
  }
case "folder": // the system's own folder picker: Go to Folder, then Open
  sleep(2)
  key(5, [.maskCommand, .maskShift]); sleep(2)
  for c in a[2] {
    let u = Array(String(c).utf16)
    for d in [true, false] { let e = CGEvent(keyboardEventSource: nil, virtualKey: 0, keyDown: d)!; e.flags = []; e.keyboardSetUnicodeString(stringLength: u.count, unicodeString: u); e.post(tap: .cghidEventTap) }
    usleep(15_000)
  }
  sleep(1); key(36); sleep(2)
case "front": // is UndoBox the window in use?
  exit(NSWorkspace.shared.frontmostApplication?.bundleIdentifier == "io.undobox.app" ? 0 : 1)
case "close": // the red button in the corner
  for p in apps() {
    guard let ws = get(p, "AXWindows") as? [AXUIElement], let w = ws.first, let b = get(w, "AXCloseButton") else { continue }
    let r = rect(b as! AXUIElement); click(CGPoint(x: r.midX, y: r.midY)); exit(0)
  }
  exit(1)
default: exit(2)
}
