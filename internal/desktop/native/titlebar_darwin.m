#import <AppKit/AppKit.h>

void setMacWindowAppearance(int dark) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (@available(macOS 10.14, *)) {
            NSApp.appearance = [NSAppearance appearanceNamed:dark ? NSAppearanceNameDarkAqua : NSAppearanceNameAqua];
        }
    });
}

void getMacWindowGeometry(int *width, int *height, int *maximised) {
    void (^readGeometry)(void) = ^{
        NSWindow *window = NSApp.mainWindow;
        if (!window || window.isMiniaturized || (window.styleMask & NSWindowStyleMaskFullScreen)) {
            return;
        }
        if (window.isZoomed) {
            *maximised = 1;
            return;
        }
        // Wails accepts content dimensions when creating the window.
        NSRect content = [window contentRectForFrameRect:window.frame];
        *width = (int)content.size.width;
        *height = (int)content.size.height;
    };
    if ([NSThread isMainThread]) {
        readGeometry();
    } else {
        dispatch_sync(dispatch_get_main_queue(), readGeometry);
    }
}
