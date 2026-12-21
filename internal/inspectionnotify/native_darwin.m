#import <Foundation/Foundation.h>
#import <UserNotifications/UserNotifications.h>

extern void tfInspectionClicked(const char *);
extern void tfPermissionChanged(void);

API_AVAILABLE(macos(10.14))
@interface TFInspectionDelegate : NSObject <UNUserNotificationCenterDelegate>
@end

@implementation TFInspectionDelegate
- (void)userNotificationCenter:(UNUserNotificationCenter *)center
       willPresentNotification:(UNNotification *)notification
         withCompletionHandler:(void (^)(UNNotificationPresentationOptions))completion {
    if (@available(macOS 11.0, *)) {
        completion(UNNotificationPresentationOptionBanner | UNNotificationPresentationOptionList);
    } else {
        completion(UNNotificationPresentationOptionAlert);
    }
}

- (void)userNotificationCenter:(UNUserNotificationCenter *)center
didReceiveNotificationResponse:(UNNotificationResponse *)response
         withCompletionHandler:(void (^)(void))completion {
    if ([response.actionIdentifier isEqualToString:UNNotificationDefaultActionIdentifier]) {
        tfInspectionClicked(response.notification.request.identifier.UTF8String);
    }
    completion();
}
@end

static TFInspectionDelegate *delegate API_AVAILABLE(macos(10.14));

int tfInstallDelegate(void) {
    @autoreleasepool {
        if (@available(macOS 10.14, *)) {
            // Calling currentNotificationCenter from an unbundled CLI can abort.
            NSBundle *bundle = NSBundle.mainBundle;
            if (!bundle.bundleIdentifier || ![bundle.bundlePath.pathExtension isEqualToString:@"app"]) return 0;
            delegate = [TFInspectionDelegate new];
            UNUserNotificationCenter.currentNotificationCenter.delegate = delegate;
            return 1;
        }
        return 0;
    }
}

void tfRemoveDelegate(void) {
    @autoreleasepool {
        if (@available(macOS 10.14, *)) {
            UNUserNotificationCenter.currentNotificationCenter.delegate = nil;
            [delegate release];
            delegate = nil;
        }
    }
}

// Calls run on Go worker threads. Bound the wait if the system daemon stalls.
// Copied completion blocks retain the semaphore even after a timeout.
int tfPermission(void) {
    @autoreleasepool {
        if (@available(macOS 10.14, *)) {
            dispatch_semaphore_t done = dispatch_semaphore_create(0);
            __block int result = 0;
            [UNUserNotificationCenter.currentNotificationCenter getNotificationSettingsWithCompletionHandler:^(UNNotificationSettings *settings) {
                switch (settings.authorizationStatus) {
                    case UNAuthorizationStatusNotDetermined: result = 1; break;
                    case UNAuthorizationStatusDenied: result = 2; break;
                    case UNAuthorizationStatusAuthorized:
                        result = settings.alertSetting == UNNotificationSettingEnabled ? 3 : 4;
                        break;
                    default: result = 4; break;
                }
                dispatch_semaphore_signal(done);
            }];
            long timeout = dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, NSEC_PER_SEC));
            dispatch_release(done);
            return timeout ? 0 : result;
        }
        return 0;
    }
}

void tfRequestPermission(void) {
    @autoreleasepool {
        if (@available(macOS 10.14, *)) {
            [UNUserNotificationCenter.currentNotificationCenter requestAuthorizationWithOptions:UNAuthorizationOptionAlert
                completionHandler:^(BOOL granted, NSError *error) { tfPermissionChanged(); }];
        }
    }
}

int tfSend(const char *eventID, const char *title, const char *body) {
    @autoreleasepool {
        if (@available(macOS 10.14, *)) {
            UNMutableNotificationContent *content = [UNMutableNotificationContent new];
            content.title = [NSString stringWithUTF8String:title];
            content.body = [NSString stringWithUTF8String:body];
            UNNotificationRequest *request = [UNNotificationRequest requestWithIdentifier:[NSString stringWithUTF8String:eventID]
                                                                                  content:content trigger:nil];
            [content release];
            dispatch_semaphore_t done = dispatch_semaphore_create(0);
            __block BOOL accepted = NO;
            [UNUserNotificationCenter.currentNotificationCenter addNotificationRequest:request withCompletionHandler:^(NSError *error) {
                accepted = error == nil;
                dispatch_semaphore_signal(done);
            }];
            long timeout = dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC));
            dispatch_release(done);
            return !timeout && accepted;
        }
        return 0;
    }
}
