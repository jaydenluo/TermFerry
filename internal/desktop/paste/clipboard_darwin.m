#import <AppKit/AppKit.h>
#include <string.h>

char *tfPasteFiles(void) {
    @autoreleasepool {
        NSPasteboard *board = [NSPasteboard generalPasteboard];
        NSArray *urls = [board readObjectsForClasses:@[[NSURL class]]
            options:@{NSPasteboardURLReadingFileURLsOnlyKey: @YES}];
        NSMutableArray *paths = [NSMutableArray array];
        for (NSURL *url in urls) {
            if (url.isFileURL && url.path.length) [paths addObject:url.path];
        }
        if (!paths.count) return NULL;
        NSData *data = [NSJSONSerialization dataWithJSONObject:paths options:0 error:nil];
        if (!data) return NULL;
        return strndup(data.bytes, data.length);
    }
}
