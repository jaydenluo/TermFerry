#import <AppKit/AppKit.h>
#include <string.h>

// Wails OpenMultipleFilesDialog only permits files. Allow both kinds of URLs
// in one panel and encode the paths without relying on a filename delimiter.
char *pickMacUploadPaths(const char *title) {
    __block char *result = NULL;
    void (^choose)(void) = ^{
        @autoreleasepool {
            NSOpenPanel *panel = [NSOpenPanel openPanel];
            panel.title = [NSString stringWithUTF8String:title];
            panel.canChooseFiles = YES;
            panel.canChooseDirectories = YES;
            panel.allowsMultipleSelection = YES;
            panel.canCreateDirectories = NO;
            NSMutableArray *paths = [NSMutableArray array];
            if ([panel runModal] == NSModalResponseOK) {
                for (NSURL *url in panel.URLs) {
                    [paths addObject:url.path];
                }
            }
            NSData *json = [NSJSONSerialization dataWithJSONObject:paths options:0 error:NULL];
            if (json) {
                result = strndup(json.bytes, json.length);
            }
        }
    };
    if ([NSThread isMainThread]) {
        choose();
    } else {
        dispatch_sync(dispatch_get_main_queue(), choose);
    }
    return result;
}
