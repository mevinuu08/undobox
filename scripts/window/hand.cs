// A robot hand for Windows: finds things in UndoBox's window by the name a
// screen reader would say, and uses the real mouse and keyboard on them.
using System; using System.Collections.Generic; using System.Diagnostics; using System.Drawing; using System.Drawing.Imaging;
using System.Runtime.InteropServices; using System.Text.RegularExpressions; using System.Threading; using System.Windows.Automation;
static class Hand {
  [DllImport("user32.dll")] static extern bool SetCursorPos(int x, int y);
  [DllImport("user32.dll")] static extern void mouse_event(uint f, uint x, uint y, uint d, UIntPtr e);
  [DllImport("user32.dll")] static extern bool SetProcessDPIAware();
  [DllImport("user32.dll")] static extern int GetSystemMetrics(int i);
  [DllImport("user32.dll")] static extern void keybd_event(byte k, byte s, uint f, UIntPtr e);
  [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint p);
  [DllImport("user32.dll")] static extern IntPtr WindowFromPoint(Point p);
  [DllImport("user32.dll")] static extern IntPtr GetAncestor(IntPtr h, uint f);
  [DllImport("user32.dll")] static extern bool SetWindowPos(IntPtr h, IntPtr after, int x, int y, int w, int hh, uint f);
  static readonly ControlType[] Press = { ControlType.Button, ControlType.CheckBox, ControlType.RadioButton, ControlType.SplitButton, ControlType.Edit };
  static bool Pressable(AutomationElement e) { try { return Array.IndexOf(Press, e.Current.ControlType) >= 0; } catch (ElementNotAvailableException) { return false; } }
  static IEnumerable<AutomationElement> All(bool press) {
    foreach (var p in Process.GetProcessesByName("UndoBoxApp")) {
      AutomationElementCollection wins;
      try { wins = AutomationElement.RootElement.FindAll(TreeScope.Children, new PropertyCondition(AutomationElement.ProcessIdProperty, p.Id)); } catch { continue; }
      foreach (AutomationElement w in wins) {
        yield return w;
        AutomationElementCollection els;
        try { els = w.FindAll(TreeScope.Descendants, Condition.TrueCondition); } catch { continue; }
        foreach (AutomationElement e in els) if (!press || Pressable(e)) yield return e;
      }
    }
  }
  static AutomationElement Find(string name, bool press) {
    var re = new Regex("^" + Regex.Escape(name).Replace("\\*", ".*") + "$", RegexOptions.Singleline);
    foreach (var e in All(press)) try { if (re.IsMatch(e.Current.Name) && !e.Current.BoundingRectangle.IsEmpty) return e; } catch (ElementNotAvailableException) {}
    return null;
  }
  static string Owner(IntPtr h) { uint pid; GetWindowThreadProcessId(h, out pid); return Process.GetProcessById((int)pid).ProcessName; }
  static string Over(int x, int y) { return Owner(GetAncestor(WindowFromPoint(new Point(x, y)), 2)); }

  // Windows on a CI machine opens windows of its own at any time. If one covers
  // the place to click, say so and lift UndoBox above it.
  static void Clear(int x, int y) {
    var name = Over(x, y);
    if (name == "UndoBoxApp") return;
    Console.WriteLine("note: a window of " + name + " was in the way");
    foreach (var p in Process.GetProcessesByName("UndoBoxApp")) if (p.MainWindowHandle != IntPtr.Zero)
      foreach (var place in new[] { -1, -2 }) SetWindowPos(p.MainWindowHandle, new IntPtr(place), 0, 0, 0, 0, 3);
    Thread.Sleep(300);
  }
  static int Main(string[] a) {
    SetProcessDPIAware();
    var until = DateTime.Now.AddSeconds(a.Length > 2 ? int.Parse(a[2]) : 25);
    switch (a[0]) {
      case "tree":
        foreach (var e in All(false)) try { Console.WriteLine(e.Current.ControlType.ProgrammaticName.Replace("ControlType.", "") + " | " + e.Current.Name + " | " + e.Current.BoundingRectangle); } catch {}
        return 0;
      case "wait": case "click":
        for (;;) {
          var e = Find(a[1], a[0] == "click");
          if (e != null && (a[0] == "wait" || e.Current.IsEnabled)) {
            if (a[0] == "wait") return 0;
            var r = e.Current.BoundingRectangle; Thread.Sleep(250); // let it stop moving
            var s = e.Current.BoundingRectangle; if (r != s) continue;
            Clear((int)(r.X + r.Width / 2), (int)(r.Y + r.Height / 2));
            SetCursorPos((int)(r.X + r.Width / 2), (int)(r.Y + r.Height / 2)); Thread.Sleep(80);
            mouse_event(2, 0, 0, 0, UIntPtr.Zero); Thread.Sleep(60); mouse_event(4, 0, 0, 0, UIntPtr.Zero); Thread.Sleep(350);
            return 0;
          }
          if (DateTime.Now > until) { Console.Error.WriteLine("not found: " + a[1]); return 1; }
          Thread.Sleep(300);
        }
      case "folder": // the system's own folder picker
        Thread.Sleep(1500);
        System.Windows.Forms.SendKeys.SendWait("%d"); Thread.Sleep(300);
        System.Windows.Forms.SendKeys.SendWait(a[1]); Thread.Sleep(300);
        System.Windows.Forms.SendKeys.SendWait("{ENTER}"); Thread.Sleep(1200);
        return 0;
      case "run": // Windows key + R, as a person would start something
        keybd_event(0x5B, 0, 0, UIntPtr.Zero); keybd_event(0x52, 0, 0, UIntPtr.Zero); keybd_event(0x52, 0, 2, UIntPtr.Zero); keybd_event(0x5B, 0, 2, UIntPtr.Zero);
        Thread.Sleep(1500);
        System.Windows.Forms.SendKeys.SendWait("^a" + a[1] + "{ENTER}"); Thread.Sleep(500);
        return 0;
      case "front": // can a person see all of UndoBox?
        foreach (var w in All(false)) if (w.Current.ControlType == ControlType.Window && w.Current.Name == "UndoBox") {
          var r = w.Current.BoundingRectangle;
          foreach (var x in new[] { .1, .5, .9 }) foreach (var y in new[] { .1, .5, .9 }) {
            var over = Over((int)(r.X + r.Width * x), (int)(r.Y + r.Height * y));
            if (over != "UndoBoxApp") { Console.Error.WriteLine("behind a window of " + over); return 1; }
          }
          if (Owner(GetForegroundWindow()) != "UndoBoxApp") Console.WriteLine("note: in front, but the keyboard is with " + Owner(GetForegroundWindow()));
          return 0;
        }
        return 1;
      case "close": // the X in the corner
        foreach (var w in All(false)) if (w.Current.ControlType == ControlType.Window && w.Current.Name == "UndoBox") {
          var r = w.Current.BoundingRectangle;
          SetCursorPos((int)r.Right - 24, (int)r.Top + 14); Thread.Sleep(200);
          mouse_event(2, 0, 0, 0, UIntPtr.Zero); Thread.Sleep(60); mouse_event(4, 0, 0, 0, UIntPtr.Zero);
          return 0;
        }
        return 1;
      case "shot":
        using (var b = new Bitmap(GetSystemMetrics(0), GetSystemMetrics(1))) {
          using (var g = Graphics.FromImage(b)) g.CopyFromScreen(0, 0, 0, 0, b.Size);
          b.Save(a[1], ImageFormat.Png);
        }
        return 0;
    }
    return 2;
  }
}
