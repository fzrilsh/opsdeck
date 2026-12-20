#ifdef __APPLE__

#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
#import <stdlib.h>
#import <string.h>
#import <unistd.h>
#import <math.h>
#import <signal.h>
#import <libproc.h>

static char *opsdeck_strdup_nsstring(NSString *s) {
    if (!s) return strdup("");
    const char *utf8 = [s UTF8String];
    return utf8 ? strdup(utf8) : strdup("");
}

static char *opsdeck_json_to_cstr(id obj) {
    if (!obj) return strdup("{}");
    NSError *err = nil;
    NSData *data = [NSJSONSerialization dataWithJSONObject:obj options:0 error:&err];
    if (!data || err) return strdup("{}");
    NSString *str = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
    return opsdeck_strdup_nsstring(str);
}

int opsdeck_ax_is_trusted(void) {
    return AXIsProcessTrusted() ? 1 : 0;
}

int opsdeck_screen_recording_trusted(void) {
    if (@available(macOS 10.15, *)) {
        return CGPreflightScreenCaptureAccess() ? 1 : 0;
    }
    return 1;
}

void opsdeck_display_bounds(double *w, double *h) {
    CGRect b = CGDisplayBounds(CGMainDisplayID());
    if (w) *w = (double)b.size.width;
    if (h) *h = (double)b.size.height;
}

void opsdeck_mouse_location(double *x, double *y) {
    CGEventRef ev = CGEventCreate(NULL);
    if (ev) {
        CGPoint pt = CGEventGetLocation(ev);
        if (x) *x = (double)pt.x;
        if (y) *y = (double)pt.y;
        CFRelease(ev);
    } else {
        if (x) *x = 0.0;
        if (y) *y = 0.0;
    }
}

static BOOL opsdeck_is_screen_locked(void) {
    CFDictionaryRef sess = CGSessionCopyCurrentDictionary();
    if (!sess) {
        return NO;
    }
    BOOL isLocked = NO;
    CFTypeRef locked = CFDictionaryGetValue(sess, CFSTR("CGSSessionScreenIsLocked"));
    if (locked && CFGetTypeID(locked) == CFBooleanGetTypeID() && CFBooleanGetValue((CFBooleanRef)locked)) {
        isLocked = YES;
    }
    CFRelease(sess);
    return isLocked;
}

static BOOL opsdeck_pid_alive(pid_t pid) {
    return (pid > 0 && kill(pid, 0) == 0);
}

static BOOL opsdeck_is_loginwindow_app(NSString *name, NSString *bid) {
    NSString *bidLow = [bid ?: @"" lowercaseString];
    NSString *nameLow = [name ?: @"" lowercaseString];
    return [bidLow isEqualToString:@"com.apple.loginwindow"] || [nameLow isEqualToString:@"loginwindow"];
}

static void opsdeck_live_frontmost_app(pid_t *outPid, NSString * __autoreleasing *outName, NSString * __autoreleasing *outBid) {
    if (opsdeck_is_screen_locked()) {
        if (outPid) *outPid = 0;
        if (outName) *outName = @"loginwindow";
        if (outBid) *outBid = @"com.apple.loginwindow";
        return;
    }

    pid_t pid = 0;
    NSString *name = @"";
    NSString *bid = @"";
    NSRunningApplication *app = nil;

    // 1. Authoritative Accessibility focused application (when PID is alive and not loginwindow).
    AXUIElementRef sysWide = AXUIElementCreateSystemWide();
    if (sysWide) {
        AXUIElementSetMessagingTimeout(sysWide, 0.25f);
        CFTypeRef focusedApp = NULL;
        if (AXUIElementCopyAttributeValue(sysWide, kAXFocusedApplicationAttribute, &focusedApp) == kAXErrorSuccess && focusedApp) {
            pid_t axPid = 0;
            if (AXUIElementGetPid((AXUIElementRef)focusedApp, &axPid) == kAXErrorSuccess && opsdeck_pid_alive(axPid)) {
                NSRunningApplication *axApp = [NSRunningApplication runningApplicationWithProcessIdentifier:axPid];
                if (axApp && ![axApp isTerminated]) {
                    NSString *axName = [axApp localizedName] ?: @"";
                    NSString *axBid = [axApp bundleIdentifier] ?: @"";
                    if (!opsdeck_is_loginwindow_app(axName, axBid)) {
                        pid = axPid;
                        app = axApp;
                        name = axName;
                        bid = axBid;
                    }
                }
            }
            CFRelease(focusedApp);
        }
        CFRelease(sysWide);
    }

    // 2. Live WindowServer Z-order fallback (works without NSRunLoop unlike NSWorkspace).
    if (pid <= 0) {
        CFArrayRef rawList = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
        if (rawList) {
            NSArray *arr = CFBridgingRelease(rawList);
            NSSet *skipOwners = [NSSet setWithObjects:
                @"Window Server", @"Dock", @"Control Center", @"Notification Center",
                @"Spotlight", @"loginwindow", @"SystemUIServer", nil];
            for (NSDictionary *w in arr) {
                if ([w[(id)kCGWindowLayer] intValue] != 0) continue;
                if (w[(id)kCGWindowAlpha] && [w[(id)kCGWindowAlpha] doubleValue] <= 0.01) continue;
                CGRect b = CGRectZero;
                NSDictionary *bd = w[(id)kCGWindowBounds];
                if (!bd || !CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)bd, &b)) continue;
                if (b.size.width < 80.0 || b.size.height < 40.0) continue;
                pid_t wPid = (pid_t)[w[(id)kCGWindowOwnerPID] intValue];
                if (!opsdeck_pid_alive(wPid)) continue;
                NSString *ownerName = w[(id)kCGWindowOwnerName] ?: @"";
                if ([skipOwners containsObject:ownerName]) continue;

                NSRunningApplication *wApp = [NSRunningApplication runningApplicationWithProcessIdentifier:wPid];
                if (wApp && ![wApp isTerminated]) {
                    NSString *wName = [wApp localizedName] ?: ownerName;
                    NSString *wBid = [wApp bundleIdentifier] ?: @"";
                    if (opsdeck_is_loginwindow_app(wName, wBid)) continue;
                    pid = wPid;
                    app = wApp;
                    name = wName;
                    bid = wBid;
                } else {
                    pid = wPid;
                    name = ownerName;
                    bid = @"";
                }
                break;
            }
        }
    }

    // 3. Last-resort NSWorkspace fallback, only if alive and not loginwindow.
    if (pid <= 0 && !app) {
        NSRunningApplication *wsApp = [[NSWorkspace sharedWorkspace] frontmostApplication];
        if (wsApp && opsdeck_pid_alive([wsApp processIdentifier]) && ![wsApp isTerminated]) {
            NSString *wsName = [wsApp localizedName] ?: @"";
            NSString *wsBid = [wsApp bundleIdentifier] ?: @"";
            if (!opsdeck_is_loginwindow_app(wsName, wsBid)) {
                pid = [wsApp processIdentifier];
                app = wsApp;
                name = wsName;
                bid = wsBid;
            }
        }
    }

    if (outPid) *outPid = pid;
    if (outName) *outName = name ?: @"";
    if (outBid) *outBid = bid ?: @"";
}

static NSArray<NSRunningApplication *> *opsdeck_live_running_apps(void) {
    NSMutableArray<NSRunningApplication *> *result = [NSMutableArray array];
    NSMutableSet<NSNumber *> *seenPids = [NSMutableSet set];

    CFArrayRef rawList = CGWindowListCopyWindowInfo(kCGWindowListOptionAll | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
    if (rawList) {
        NSArray *arr = CFBridgingRelease(rawList);
        for (NSDictionary *w in arr) {
            NSNumber *pidNum = w[(id)kCGWindowOwnerPID];
            if (!pidNum) continue;
            pid_t pid = (pid_t)[pidNum intValue];
            if (!opsdeck_pid_alive(pid) || [seenPids containsObject:@(pid)]) continue;
            [seenPids addObject:@(pid)];
            NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
            if (app && ![app isTerminated]) {
                [result addObject:app];
            }
        }
    }

    // Supplement with live macOS app bundle processes from libproc instead of stale NSWorkspace cache.
    int estimated = proc_listallpids(NULL, 0);
    if (estimated > 0) {
        int cap = estimated + 64;
        pid_t *pids = (pid_t *)calloc((size_t)cap, sizeof(pid_t));
        if (pids) {
            int count = proc_listallpids(pids, cap * (int)sizeof(pid_t));
            char pathBuf[PROC_PIDPATHINFO_MAXSIZE];
            for (int i = 0; i < count; i++) {
                pid_t pid = pids[i];
                if (!opsdeck_pid_alive(pid) || [seenPids containsObject:@(pid)]) continue;
                int plen = proc_pidpath(pid, pathBuf, (uint32_t)sizeof(pathBuf));
                if (plen <= 0) continue;
                if (strstr(pathBuf, ".app/Contents/MacOS/") == NULL) continue;
                [seenPids addObject:@(pid)];
                NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
                if (app && ![app isTerminated]) {
                    [result addObject:app];
                }
            }
            free(pids);
        }
    }

    return result;
}

int opsdeck_activate_app(const char *bundleIdCStr, const char *appNameCStr) {
    @autoreleasepool {
        NSString *targetBid = bundleIdCStr ? [[NSString stringWithUTF8String:bundleIdCStr] lowercaseString] : @"";
        NSString *targetName = appNameCStr ? [[NSString stringWithUTF8String:appNameCStr] lowercaseString] : @"";
        targetBid = [targetBid stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
        targetName = [targetName stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
        NSString *targetCompact = [targetName stringByReplacingOccurrencesOfString:@" " withString:@""];

        NSRunningApplication *bestApp = nil;
        int bestScore = 0;

        for (NSRunningApplication *app in opsdeck_live_running_apps()) {
            NSString *bid = [[app bundleIdentifier] lowercaseString] ?: @"";
            NSString *name = [[app localizedName] lowercaseString] ?: @"";
            NSString *nameCompact = [name stringByReplacingOccurrencesOfString:@" " withString:@""];
            int score = 0;
            if (targetBid.length > 0 && [bid isEqualToString:targetBid]) {
                score = 100;
            } else if (targetName.length > 0) {
                if ([name isEqualToString:targetName] || (targetCompact.length > 0 && [nameCompact isEqualToString:targetCompact])) {
                    score = 80;
                } else if (name.length >= 3 && ([name containsString:targetName] || [targetName containsString:name])) {
                    score = 50;
                } else if (nameCompact.length >= 3 && targetCompact.length > 0 && ([nameCompact containsString:targetCompact] || [targetCompact containsString:nameCompact])) {
                    score = 40;
                }
            }
            if (score > bestScore) {
                bestScore = score;
                bestApp = app;
            }
        }
        if (bestApp) {
            BOOL ok = [bestApp activateWithOptions:NSApplicationActivateAllWindows];
            return ok ? 1 : 0;
        }
        return 0;
    }
}

char *opsdeck_list_windows_json(void) {
    @autoreleasepool {
        CGRect disp = CGDisplayBounds(CGMainDisplayID());
        double sw = disp.size.width > 0 ? disp.size.width : 1440.0;
        double sh = disp.size.height > 0 ? disp.size.height : 900.0;

        pid_t frontPid = 0;
        NSString *frontName = @"";
        NSString *frontBid = @"";
        opsdeck_live_frontmost_app(&frontPid, &frontName, &frontBid);

        NSMutableDictionary<NSNumber *, NSString *> *bundleByPid = [NSMutableDictionary dictionary];
        for (NSRunningApplication *app in opsdeck_live_running_apps()) {
            if (app.bundleIdentifier) {
                bundleByPid[@(app.processIdentifier)] = app.bundleIdentifier;
            }
        }

        CFArrayRef rawList = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
        NSArray *arr = rawList ? CFBridgingRelease(rawList) : @[];

        NSMutableArray *windows = [NSMutableArray array];
        for (NSDictionary *w in arr) {
            NSNumber *pidNum = w[(id)kCGWindowOwnerPID];
            int pid = pidNum ? [pidNum intValue] : 0;
            int layer = w[(id)kCGWindowLayer] ? [w[(id)kCGWindowLayer] intValue] : 0;
            if (layer != 0 && !(pid == frontPid && layer <= 8)) {
                continue;
            }
            if (w[(id)kCGWindowAlpha] && [w[(id)kCGWindowAlpha] doubleValue] <= 0.01) {
                continue;
            }
            CGRect b = CGRectZero;
            NSDictionary *boundsDict = w[(id)kCGWindowBounds];
            if (!boundsDict || !CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)boundsDict, &b)) {
                continue;
            }
            if (b.size.width < 50.0 || b.size.height < 50.0) {
                continue;
            }

            NSString *ownerName = w[(id)kCGWindowOwnerName] ?: @"";
            if ([ownerName isEqualToString:@"Window Server"] || [ownerName isEqualToString:@"Dock"]) {
                continue;
            }
            NSString *title = w[(id)kCGWindowName] ?: @"";
            NSString *bid = bundleByPid[@(pid)] ?: @"";
            int winId = w[(id)kCGWindowNumber] ? [w[(id)kCGWindowNumber] intValue] : 0;

            double nx = fmax(0.0, fmin(1.0, b.origin.x / sw));
            double ny = fmax(0.0, fmin(1.0, b.origin.y / sh));
            double nw = fmax(0.0, fmin(1.0 - nx, b.size.width / sw));
            double nh = fmax(0.0, fmin(1.0 - ny, b.size.height / sh));

            [windows addObject:@{
                @"windowId": @(winId),
                @"pid": @(pid),
                @"appName": ownerName,
                @"bundleId": bid,
                @"title": title,
                @"layer": @(layer),
                @"isFrontmost": (pid == frontPid) ? @YES : @NO,
                @"bounds": @{
                    @"x": @(round(b.origin.x * 10.0) / 10.0),
                    @"y": @(round(b.origin.y * 10.0) / 10.0),
                    @"w": @(round(b.size.width * 10.0) / 10.0),
                    @"h": @(round(b.size.height * 10.0) / 10.0),
                },
                @"boundsNorm": @{
                    @"x": @(round(nx * 10000.0) / 10000.0),
                    @"y": @(round(ny * 10000.0) / 10000.0),
                    @"w": @(round(nw * 10000.0) / 10000.0),
                    @"h": @(round(nh * 10000.0) / 10000.0),
                },
            }];
        }

        NSDictionary *res = @{
            @"frontmostApp": frontName,
            @"frontmostBundleId": frontBid,
            @"frontmostPid": @(frontPid),
            @"screenLocked": opsdeck_is_screen_locked() ? @YES : @NO,
            @"screenWidth": @(sw),
            @"screenHeight": @(sh),
            @"accessibilityTrusted": AXIsProcessTrusted() ? @YES : @NO,
            @"screenRecordingTrusted": opsdeck_screen_recording_trusted() ? @YES : @NO,
            @"windows": windows,
        };
        return opsdeck_json_to_cstr(res);
    }
}

static NSString *axCopyStringAttr(AXUIElementRef el, CFStringRef attr) {
    CFTypeRef val = NULL;
    if (AXUIElementCopyAttributeValue(el, attr, &val) != kAXErrorSuccess || !val) {
        return @"";
    }
    NSString *out = @"";
    if (CFGetTypeID(val) == CFStringGetTypeID()) {
        out = [(__bridge NSString *)val copy];
    } else if (CFGetTypeID(val) == CFNumberGetTypeID()) {
        out = [(__bridge NSNumber *)val stringValue];
    } else if (CFGetTypeID(val) == CFBooleanGetTypeID()) {
        out = CFBooleanGetValue((CFBooleanRef)val) ? @"true" : @"false";
    }
    CFRelease(val);
    return out ?: @"";
}

static BOOL axCopyBoolAttr(AXUIElementRef el, CFStringRef attr, BOOL defaultVal) {
    CFTypeRef val = NULL;
    if (AXUIElementCopyAttributeValue(el, attr, &val) != kAXErrorSuccess || !val) {
        return defaultVal;
    }
    BOOL res = defaultVal;
    if (CFGetTypeID(val) == CFBooleanGetTypeID()) {
        res = CFBooleanGetValue((CFBooleanRef)val) ? YES : NO;
    } else if (CFGetTypeID(val) == CFNumberGetTypeID()) {
        res = [(__bridge NSNumber *)val boolValue];
    }
    CFRelease(val);
    return res;
}

static BOOL axCopyRect(AXUIElementRef el, CGRect *outRect) {
    CFTypeRef posVal = NULL;
    CFTypeRef sizeVal = NULL;
    if (AXUIElementCopyAttributeValue(el, kAXPositionAttribute, &posVal) != kAXErrorSuccess || !posVal) {
        return NO;
    }
    if (AXUIElementCopyAttributeValue(el, kAXSizeAttribute, &sizeVal) != kAXErrorSuccess || !sizeVal) {
        CFRelease(posVal);
        return NO;
    }
    CGPoint pt = CGPointZero;
    CGSize sz = CGSizeZero;
    BOOL ok1 = AXValueGetValue((AXValueRef)posVal, kAXValueTypeCGPoint, &pt);
    BOOL ok2 = AXValueGetValue((AXValueRef)sizeVal, kAXValueTypeCGSize, &sz);
    CFRelease(posVal);
    CFRelease(sizeVal);
    if (!ok1 || !ok2) return NO;
    *outRect = CGRectMake(pt.x, pt.y, sz.width, sz.height);
    return YES;
}

static BOOL axHasPressAction(AXUIElementRef el) {
    CFArrayRef actionsRef = NULL;
    if (AXUIElementCopyActionNames(el, &actionsRef) != kAXErrorSuccess || !actionsRef) {
        return NO;
    }
    NSArray *actions = CFBridgingRelease(actionsRef);
    return [actions containsObject:(__bridge NSString *)kAXPressAction];
}

static NSString *trimClampString(NSString *s, NSUInteger maxLen) {
    if (!s || s.length == 0) return @"";
    NSString *trimmed = [s stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
    trimmed = [trimmed stringByReplacingOccurrencesOfString:@"\r" withString:@" "];
    trimmed = [trimmed stringByReplacingOccurrencesOfString:@"\n" withString:@" "];
    if (trimmed.length > maxLen) {
        return [trimmed substringToIndex:maxLen];
    }
    return trimmed;
}

static NSSet<NSString *> *interactiveAXRoles(void) {
    static NSSet<NSString *> *roles = nil;
    static dispatch_once_t onceToken;
    dispatch_once(&onceToken, ^{
        roles = [NSSet setWithArray:@[
            @"AXButton",
            @"AXTextField",
            @"AXTextArea",
            @"AXSearchField",
            @"AXSecureTextField",
            @"AXMenuItem",
            @"AXMenuBarItem",
            @"AXMenuButton",
            @"AXPopUpButton",
            @"AXComboBox",
            @"AXCheckBox",
            @"AXRadioButton",
            @"AXTab",
            @"AXLink",
            @"AXRow",
            @"AXCell",
            @"AXStaticText",
            @"AXSlider",
            @"AXDisclosureTriangle",
            @"AXIncrementor",
            @"AXSwitch",
        ]];
    });
    return roles;
}

typedef struct {
    int maxElements;
    int maxDepth;
    double screenW;
    double screenH;
    double winArea;
    NSString * __unsafe_unretained bundleId;
    NSMutableArray * __unsafe_unretained elements;
    NSMutableSet<NSString *> * __unsafe_unretained seen;
    int progressIndicators;
} AXScanContext;

static void scanAXNode(AXUIElementRef el, int depth, AXScanContext *ctx) {
    if (!el || depth > ctx->maxDepth || (int)ctx->elements.count >= ctx->maxElements) {
        return;
    }

    NSString *role = axCopyStringAttr(el, kAXRoleAttribute);
    if ([role isEqualToString:@"AXProgressIndicator"] || [role isEqualToString:@"AXBusyIndicator"]) {
        ctx->progressIndicators++;
    }

    CGRect rect = CGRectZero;
    BOOL hasRect = axCopyRect(el, &rect);

    // Skip completely invisible or zero-sized subtrees when rect is known and clearly tiny/offscreen.
    if (hasRect) {
        if (rect.size.width < 1.0 || rect.size.height < 1.0) {
            return;
        }
        if (rect.origin.x + rect.size.width < -5.0 || rect.origin.y + rect.size.height < -5.0 ||
            rect.origin.x > ctx->screenW + 5.0 || rect.origin.y > ctx->screenH + 5.0) {
            return;
        }
    }

    NSSet<NSString *> *roles = interactiveAXRoles();
    BOOL isInteractiveRole = [roles containsObject:role];
    BOOL isClickableGroup = NO;
    BOOL hasPress = NO;

    if (isInteractiveRole) {
        hasPress = axHasPressAction(el);
    } else if (hasRect && ([role isEqualToString:@"AXGroup"] || [role isEqualToString:@"AXImage"])) {
        double area = rect.size.width * rect.size.height;
        if (ctx->winArea <= 0 || area < ctx->winArea * 0.75) {
            hasPress = axHasPressAction(el);
            if (hasPress) {
                isClickableGroup = YES;
            }
        }
    }

    if ((isInteractiveRole || isClickableGroup) && hasRect) {
        NSString *subrole = trimClampString(axCopyStringAttr(el, kAXSubroleAttribute), 64);
        NSString *identifier = trimClampString(axCopyStringAttr(el, kAXIdentifierAttribute), 96);
        NSString *title = trimClampString(axCopyStringAttr(el, kAXTitleAttribute), 120);
        NSString *desc = trimClampString(axCopyStringAttr(el, kAXDescriptionAttribute), 120);
        NSString *placeholder = trimClampString(axCopyStringAttr(el, kAXPlaceholderValueAttribute), 120);
        NSString *value = @"";
        if ([role isEqualToString:@"AXSecureTextField"]) {
            value = @"***";
        } else {
            value = trimClampString(axCopyStringAttr(el, kAXValueAttribute), 120);
        }

        BOOL isTextInput = ([role isEqualToString:@"AXTextField"] ||
                            [role isEqualToString:@"AXTextArea"] ||
                            [role isEqualToString:@"AXSearchField"] ||
                            [role isEqualToString:@"AXSecureTextField"] ||
                            [role isEqualToString:@"AXComboBox"]);

        NSString *label = @"";
        if (title.length > 0) {
            label = title;
        } else if (desc.length > 0) {
            label = desc;
        } else if (isTextInput && placeholder.length > 0) {
            label = placeholder;
        } else if (!isTextInput && value.length > 0) {
            label = value;
        }

        BOOL include = YES;
        if ([role isEqualToString:@"AXStaticText"]) {
            if (label.length == 0 || label.length > 90) {
                include = NO;
            }
        } else if (isClickableGroup) {
            if (label.length == 0 && identifier.length == 0) {
                include = NO;
            }
        } else if ([role isEqualToString:@"AXRow"] || [role isEqualToString:@"AXCell"]) {
            // Include rows/cells when they have label/identifier or press action
            if (label.length == 0 && identifier.length == 0 && !hasPress) {
                include = NO;
            }
        }

        if (include) {
            double cx = rect.origin.x + rect.size.width / 2.0;
            double cy = rect.origin.y + rect.size.height / 2.0;
            NSString *dedupKey = [NSString stringWithFormat:@"%@|%@|%ld|%ld",
                role, label, (long)llround(cx / 2.0), (long)llround(cy / 2.0)];
            if (![ctx->seen containsObject:dedupKey]) {
                [ctx->seen addObject:dedupKey];

                double nx = fmax(0.0, fmin(1.0, rect.origin.x / ctx->screenW));
                double ny = fmax(0.0, fmin(1.0, rect.origin.y / ctx->screenH));
                double nw = fmax(0.0, fmin(1.0 - nx, rect.size.width / ctx->screenW));
                double nh = fmax(0.0, fmin(1.0 - ny, rect.size.height / ctx->screenH));
                double ncx = fmax(0.0, fmin(1.0, cx / ctx->screenW));
                double ncy = fmax(0.0, fmin(1.0, cy / ctx->screenH));

                BOOL enabled = axCopyBoolAttr(el, kAXEnabledAttribute, YES);
                BOOL focused = axCopyBoolAttr(el, kAXFocusedAttribute, NO);

                NSDictionary *boundsNorm = @{
                    @"x": @(round(nx * 10000.0) / 10000.0),
                    @"y": @(round(ny * 10000.0) / 10000.0),
                    @"w": @(round(nw * 10000.0) / 10000.0),
                    @"h": @(round(nh * 10000.0) / 10000.0),
                };
                NSDictionary *zoneHint = @{
                    @"x": @(round(ncx * 10000.0) / 10000.0),
                    @"y": @(round(ncy * 10000.0) / 10000.0),
                };

                NSMutableDictionary *locator = [NSMutableDictionary dictionary];
                if (ctx->bundleId.length > 0) locator[@"appBundleId"] = ctx->bundleId;
                if (role.length > 0) locator[@"role"] = role;
                if (subrole.length > 0) locator[@"subrole"] = subrole;
                if (identifier.length > 0) locator[@"identifier"] = identifier;
                if (label.length > 0) locator[@"label"] = label;
                if (placeholder.length > 0) locator[@"placeholder"] = placeholder;
                locator[@"zoneHint"] = zoneHint;

                NSString *ref = [NSString stringWithFormat:@"e%lu", (unsigned long)(ctx->elements.count + 1)];
                NSMutableDictionary *item = [NSMutableDictionary dictionaryWithDictionary:@{
                    @"ref": ref,
                    @"role": role,
                    @"enabled": enabled ? @YES : @NO,
                    @"focused": focused ? @YES : @NO,
                    @"hasPress": hasPress ? @YES : @NO,
                    @"boundsNorm": boundsNorm,
                    @"boundsPt": @{
                        @"x": @(round(rect.origin.x * 10.0) / 10.0),
                        @"y": @(round(rect.origin.y * 10.0) / 10.0),
                        @"w": @(round(rect.size.width * 10.0) / 10.0),
                        @"h": @(round(rect.size.height * 10.0) / 10.0),
                    },
                    @"centerPt": @{
                        @"x": @(round(cx * 10.0) / 10.0),
                        @"y": @(round(cy * 10.0) / 10.0),
                    },
                    @"locator": locator,
                }];
                if (subrole.length > 0) item[@"subrole"] = subrole;
                if (identifier.length > 0) item[@"identifier"] = identifier;
                if (label.length > 0) item[@"label"] = label;
                if (value.length > 0) item[@"value"] = value;
                if (placeholder.length > 0) item[@"placeholder"] = placeholder;

                [ctx->elements addObject:item];
            }
        }
    }

    if ((int)ctx->elements.count >= ctx->maxElements) {
        return;
    }

    // Prefer AXVisibleChildren on virtualized lists/tables/scroll areas to avoid scanning thousands of offscreen rows.
    CFTypeRef childrenRef = NULL;
    BOOL usedVisible = NO;
    if ([role isEqualToString:@"AXTable"] || [role isEqualToString:@"AXOutline"] ||
        [role isEqualToString:@"AXList"] || [role isEqualToString:@"AXScrollArea"]) {
        if (AXUIElementCopyAttributeValue(el, kAXVisibleChildrenAttribute, &childrenRef) == kAXErrorSuccess && childrenRef) {
            usedVisible = YES;
        }
    }
    if (!usedVisible) {
        if (AXUIElementCopyAttributeValue(el, kAXChildrenAttribute, &childrenRef) != kAXErrorSuccess || !childrenRef) {
            return;
        }
    }
    if (CFGetTypeID(childrenRef) != CFArrayGetTypeID()) {
        CFRelease(childrenRef);
        return;
    }
    NSArray *children = CFBridgingRelease(childrenRef);
    NSUInteger limit = children.count;
    if (limit > 250) limit = 250;
    for (NSUInteger i = 0; i < limit; i++) {
        if ((int)ctx->elements.count >= ctx->maxElements) break;
        AXUIElementRef child = (__bridge AXUIElementRef)children[i];
        scanAXNode(child, depth + 1, ctx);
    }
}

char *opsdeck_probe_app_json(const char *bundleIdCStr, const char *appNameCStr) {
    @autoreleasepool {
        NSString *targetBid = bundleIdCStr ? [[NSString stringWithUTF8String:bundleIdCStr] lowercaseString] : @"";
        NSString *targetName = appNameCStr ? [[NSString stringWithUTF8String:appNameCStr] lowercaseString] : @"";
        targetBid = [targetBid stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
        targetName = [targetName stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
        NSString *targetCompact = [targetName stringByReplacingOccurrencesOfString:@" " withString:@""];

        pid_t frontPid = 0;
        NSString *frontName = @"";
        NSString *frontBid = @"";
        opsdeck_live_frontmost_app(&frontPid, &frontName, &frontBid);

        int bestScore = -1;
        pid_t matchedPid = 0;
        NSString *matchedName = @"";
        NSString *matchedBid = @"";
        BOOL finishedLaunching = NO;
        BOOL isFrontmost = NO;

        if (targetBid.length > 0 || targetName.length > 0) {
            for (NSRunningApplication *app in opsdeck_live_running_apps()) {
                NSString *bid = [app bundleIdentifier] ?: @"";
                NSString *name = [app localizedName] ?: @"";
                NSString *bidLow = [bid lowercaseString];
                NSString *nameLow = [name lowercaseString];
                NSString *nameCompact = [nameLow stringByReplacingOccurrencesOfString:@" " withString:@""];

                int score = 0;
                if (targetBid.length > 0 && [bidLow isEqualToString:targetBid]) {
                    score = 100;
                } else if (targetName.length > 0) {
                    if ([nameLow isEqualToString:targetName] || (targetCompact.length > 0 && [nameCompact isEqualToString:targetCompact])) {
                        score = 80;
                    } else if (nameLow.length >= 3 && ([nameLow containsString:targetName] || [targetName containsString:nameLow])) {
                        score = 50;
                    } else if (nameCompact.length >= 3 && targetCompact.length > 0 && ([nameCompact containsString:targetCompact] || [targetCompact containsString:nameCompact])) {
                        score = 40;
                    }
                }
                if (score == 0) continue;
                pid_t pid = [app processIdentifier];
                if (pid == frontPid) score += 10;
                if (score > bestScore) {
                    bestScore = score;
                    matchedPid = pid;
                    matchedName = name;
                    matchedBid = bid;
                    finishedLaunching = [app isFinishedLaunching];
                    isFrontmost = (pid == frontPid);
                }
            }
        }

        int winCount = 0;
        int maxW = 0;
        int maxH = 0;
        NSString *winTitle = @"";
        if (matchedPid > 0) {
            CFArrayRef rawList = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
            NSArray *arr = rawList ? CFBridgingRelease(rawList) : @[];
            for (NSDictionary *w in arr) {
                if ([w[(id)kCGWindowOwnerPID] intValue] != matchedPid) continue;
                if ([w[(id)kCGWindowLayer] intValue] != 0) continue;
                if (w[(id)kCGWindowAlpha] && [w[(id)kCGWindowAlpha] doubleValue] <= 0.01) continue;
                CGRect b = CGRectZero;
                NSDictionary *bd = w[(id)kCGWindowBounds];
                if (!bd || !CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)bd, &b)) continue;
                if (b.size.width < 200.0 || b.size.height < 150.0) continue;
                winCount++;
                if (b.size.width * b.size.height > (double)maxW * (double)maxH) {
                    maxW = (int)llround(b.size.width);
                    maxH = (int)llround(b.size.height);
                    winTitle = w[(id)kCGWindowName] ?: @"";
                }
            }
        }

        BOOL axTrusted = AXIsProcessTrusted() ? YES : NO;
        int interactiveCount = 0;
        BOOL hasProgressOnly = NO;
        if (matchedPid > 0 && isFrontmost && winCount > 0 && axTrusted) {
            AXUIElementRef appEl = AXUIElementCreateApplication(matchedPid);
            if (appEl) {
                AXUIElementSetMessagingTimeout(appEl, 0.35f);
                AXUIElementSetAttributeValue(appEl, CFSTR("AXEnhancedUserInterface"), kCFBooleanTrue);
                AXUIElementSetAttributeValue(appEl, CFSTR("AXManualAccessibility"), kCFBooleanTrue);

                CFTypeRef winRef = NULL;
                if (AXUIElementCopyAttributeValue(appEl, kAXFocusedWindowAttribute, &winRef) != kAXErrorSuccess || !winRef) {
                    AXUIElementCopyAttributeValue(appEl, kAXMainWindowAttribute, &winRef);
                }
                if (winRef) {
                    NSString *axTitle = trimClampString(axCopyStringAttr((AXUIElementRef)winRef, kAXTitleAttribute), 120);
                    if (axTitle.length > 0) winTitle = axTitle;

                    CGRect disp = CGDisplayBounds(CGMainDisplayID());
                    NSMutableArray *elems = [NSMutableArray array];
                    NSMutableSet *seen = [NSMutableSet set];
                    AXScanContext sctx = {
                        .maxElements = 40,
                        .maxDepth = 16,
                        .screenW = disp.size.width > 0 ? disp.size.width : 1440.0,
                        .screenH = disp.size.height > 0 ? disp.size.height : 900.0,
                        .winArea = (double)maxW * (double)maxH,
                        .bundleId = matchedBid,
                        .elements = elems,
                        .seen = seen,
                        .progressIndicators = 0,
                    };
                    scanAXNode((AXUIElementRef)winRef, 0, &sctx);
                    interactiveCount = (int)elems.count;
                    if (sctx.progressIndicators > 0 && interactiveCount == 0) {
                        hasProgressOnly = YES;
                    }
                    CFRelease(winRef);
                }
                CFRelease(appEl);
            }
        }

        NSDictionary *res = @{
            @"frontmostName": frontName,
            @"frontmostBundleId": frontBid,
            @"screenLocked": opsdeck_is_screen_locked() ? @YES : @NO,
            @"running": (matchedPid > 0) ? @YES : @NO,
            @"pid": @(matchedPid),
            @"matchedName": matchedName,
            @"matchedBundleId": matchedBid,
            @"finishedLaunching": finishedLaunching ? @YES : @NO,
            @"frontmost": isFrontmost ? @YES : @NO,
            @"windowCount": @(winCount),
            @"largestWidth": @(maxW),
            @"largestHeight": @(maxH),
            @"windowTitle": winTitle,
            @"interactiveCount": @(interactiveCount),
            @"hasProgressOnly": hasProgressOnly ? @YES : @NO,
            @"accessibilityTrusted": axTrusted ? @YES : @NO,
        };
        return opsdeck_json_to_cstr(res);
    }
}

char *opsdeck_observe_ui_json(int targetPid, int maxElements, int maxDepth) {
    @autoreleasepool {
        if (maxElements <= 0) maxElements = 120;
        if (maxDepth <= 0) maxDepth = 28;

        CGRect disp = CGDisplayBounds(CGMainDisplayID());
        double sw = disp.size.width > 0 ? disp.size.width : 1440.0;
        double sh = disp.size.height > 0 ? disp.size.height : 900.0;

        NSRunningApplication *app = nil;
        NSString *appName = @"";
        NSString *bundleId = @"";
        if (targetPid > 0) {
            app = [NSRunningApplication runningApplicationWithProcessIdentifier:targetPid];
            appName = [app localizedName] ?: @"";
            bundleId = [app bundleIdentifier] ?: @"";
        }
        if (!app) {
            opsdeck_live_frontmost_app(&targetPid, &appName, &bundleId);
        }
        BOOL axTrusted = AXIsProcessTrusted() ? YES : NO;

        NSMutableArray *elements = [NSMutableArray array];
        NSString *windowTitle = @"";
        CGRect winRect = CGRectZero;
        int progressIndicators = 0;

        if (axTrusted && targetPid > 0) {
            AXUIElementRef appEl = AXUIElementCreateApplication(targetPid);
            if (appEl) {
                AXUIElementSetMessagingTimeout(appEl, 0.8f);
                AXUIElementSetAttributeValue(appEl, CFSTR("AXEnhancedUserInterface"), kCFBooleanTrue);
                AXUIElementSetAttributeValue(appEl, CFSTR("AXManualAccessibility"), kCFBooleanTrue);

                NSMutableArray *roots = [NSMutableArray array];
                CFTypeRef focusedWin = NULL;
                if (AXUIElementCopyAttributeValue(appEl, kAXFocusedWindowAttribute, &focusedWin) == kAXErrorSuccess && focusedWin) {
                    [roots addObject:CFBridgingRelease(focusedWin)];
                } else {
                    CFTypeRef mainWin = NULL;
                    if (AXUIElementCopyAttributeValue(appEl, kAXMainWindowAttribute, &mainWin) == kAXErrorSuccess && mainWin) {
                        [roots addObject:CFBridgingRelease(mainWin)];
                    }
                }

                // Also inspect any open sheets / dialogs / popovers on the app windows list if roots empty or additional dialog exists.
                CFTypeRef winsRef = NULL;
                if (AXUIElementCopyAttributeValue(appEl, kAXWindowsAttribute, &winsRef) == kAXErrorSuccess && winsRef) {
                    if (CFGetTypeID(winsRef) == CFArrayGetTypeID()) {
                        NSArray *wins = CFBridgingRelease(winsRef);
                        for (id wObj in wins) {
                            AXUIElementRef wEl = (__bridge AXUIElementRef)wObj;
                            CGRect wr = CGRectZero;
                            if (!axCopyRect(wEl, &wr) || wr.size.width < 50 || wr.size.height < 50) continue;
                            if (roots.count == 0) {
                                [roots addObject:wObj];
                            } else {
                                NSString *sub = axCopyStringAttr(wEl, kAXSubroleAttribute);
                                if ([sub isEqualToString:@"AXDialog"] || [sub isEqualToString:@"AXSystemDialog"] || [sub isEqualToString:@"AXFloatingWindow"]) {
                                    if (![roots containsObject:wObj]) {
                                        [roots addObject:wObj];
                                    }
                                }
                            }
                        }
                    } else {
                        CFRelease(winsRef);
                    }
                }

                if (roots.count > 0) {
                    AXUIElementRef primary = (__bridge AXUIElementRef)roots[0];
                    windowTitle = trimClampString(axCopyStringAttr(primary, kAXTitleAttribute), 140);
                    axCopyRect(primary, &winRect);

                    NSMutableSet<NSString *> *seen = [NSMutableSet set];
                    AXScanContext sctx = {
                        .maxElements = maxElements,
                        .maxDepth = maxDepth,
                        .screenW = sw,
                        .screenH = sh,
                        .winArea = winRect.size.width * winRect.size.height,
                        .bundleId = bundleId,
                        .elements = elements,
                        .seen = seen,
                        .progressIndicators = 0,
                    };
                    for (id rootObj in roots) {
                        if ((int)elements.count >= maxElements) break;
                        scanAXNode((__bridge AXUIElementRef)rootObj, 0, &sctx);
                    }
                    progressIndicators = sctx.progressIndicators;
                }
                CFRelease(appEl);
            }
        }

        double wnx = fmax(0.0, fmin(1.0, winRect.origin.x / sw));
        double wny = fmax(0.0, fmin(1.0, winRect.origin.y / sh));
        double wnw = fmax(0.0, fmin(1.0 - wnx, winRect.size.width / sw));
        double wnh = fmax(0.0, fmin(1.0 - wny, winRect.size.height / sh));

        BOOL canvasLikely = (winRect.size.width >= 500.0 && winRect.size.height >= 350.0 && (int)elements.count < 5);

        NSDictionary *res = @{
            @"ok": axTrusted ? @YES : @NO,
            @"frontmostApp": appName,
            @"frontmostBundleId": bundleId,
            @"frontmostPid": @(targetPid),
            @"screenLocked": opsdeck_is_screen_locked() ? @YES : @NO,
            @"windowTitle": windowTitle,
            @"windowBounds": @{
                @"x": @(round(winRect.origin.x * 10.0) / 10.0),
                @"y": @(round(winRect.origin.y * 10.0) / 10.0),
                @"w": @(round(winRect.size.width * 10.0) / 10.0),
                @"h": @(round(winRect.size.height * 10.0) / 10.0),
            },
            @"windowBoundsNorm": @{
                @"x": @(round(wnx * 10000.0) / 10000.0),
                @"y": @(round(wny * 10000.0) / 10000.0),
                @"w": @(round(wnw * 10000.0) / 10000.0),
                @"h": @(round(wnh * 10000.0) / 10000.0),
            },
            @"screenWidth": @(sw),
            @"screenHeight": @(sh),
            @"accessibilityTrusted": axTrusted ? @YES : @NO,
            @"interactiveCount": @(elements.count),
            @"canvasLikely": canvasLikely ? @YES : @NO,
            @"hasProgressIndicator": (progressIndicators > 0) ? @YES : @NO,
            @"elements": elements,
        };
        return opsdeck_json_to_cstr(res);
    }
}

void opsdeck_mouse_click(double x, double y, int clickCount, int rightButton) {
    CGPoint pt = CGPointMake(x, y);
    CGEventRef moveEv = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, pt, kCGMouseButtonLeft);
    if (moveEv) {
        CGEventPost(kCGHIDEventTap, moveEv);
        CFRelease(moveEv);
    }
    usleep(12000);

    if (rightButton) {
        CGEventRef down = CGEventCreateMouseEvent(NULL, kCGEventRightMouseDown, pt, kCGMouseButtonRight);
        CGEventRef up = CGEventCreateMouseEvent(NULL, kCGEventRightMouseUp, pt, kCGMouseButtonRight);
        if (down) { CGEventPost(kCGHIDEventTap, down); CFRelease(down); }
        usleep(18000);
        if (up) { CGEventPost(kCGHIDEventTap, up); CFRelease(up); }
        return;
    }

    if (clickCount <= 0) clickCount = 1;
    for (int c = 1; c <= clickCount; c++) {
        CGEventRef down = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseDown, pt, kCGMouseButtonLeft);
        CGEventRef up = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseUp, pt, kCGMouseButtonLeft);
        if (down) {
            CGEventSetIntegerValueField(down, kCGMouseEventClickState, c);
            CGEventPost(kCGHIDEventTap, down);
            CFRelease(down);
        }
        usleep(18000);
        if (up) {
            CGEventSetIntegerValueField(up, kCGMouseEventClickState, c);
            CGEventPost(kCGHIDEventTap, up);
            CFRelease(up);
        }
        if (c < clickCount) usleep(25000);
    }
}

void opsdeck_mouse_drag(double x1, double y1, double x2, double y2) {
    CGPoint start = CGPointMake(x1, y1);
    CGEventRef moveEv = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, start, kCGMouseButtonLeft);
    if (moveEv) { CGEventPost(kCGHIDEventTap, moveEv); CFRelease(moveEv); }
    usleep(15000);

    CGEventRef down = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseDown, start, kCGMouseButtonLeft);
    if (down) { CGEventPost(kCGHIDEventTap, down); CFRelease(down); }
    usleep(20000);

    const int steps = 10;
    for (int i = 1; i <= steps; i++) {
        double t = (double)i / (double)steps;
        CGPoint p = CGPointMake(x1 + (x2 - x1) * t, y1 + (y2 - y1) * t);
        CGEventRef drag = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseDragged, p, kCGMouseButtonLeft);
        if (drag) { CGEventPost(kCGHIDEventTap, drag); CFRelease(drag); }
        usleep(12000);
    }

    CGPoint end = CGPointMake(x2, y2);
    CGEventRef up = CGEventCreateMouseEvent(NULL, kCGEventLeftMouseUp, end, kCGMouseButtonLeft);
    if (up) { CGEventPost(kCGHIDEventTap, up); CFRelease(up); }
}

void opsdeck_scroll(double x, double y, int moveFirst, int dx, int dy) {
    if (moveFirst) {
        CGPoint pt = CGPointMake(x, y);
        CGEventRef moveEv = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, pt, kCGMouseButtonLeft);
        if (moveEv) { CGEventPost(kCGHIDEventTap, moveEv); CFRelease(moveEv); }
        usleep(12000);
    }
    CGEventRef scrollEv = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitLine, 2, (int32_t)dy, (int32_t)dx);
    if (scrollEv) {
        CGEventPost(kCGHIDEventTap, scrollEv);
        CFRelease(scrollEv);
    }
}

void opsdeck_key_chord(int keycode, uint64_t flags) {
    CGEventRef down = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)keycode, true);
    if (down) {
        if (flags != 0) CGEventSetFlags(down, (CGEventFlags)flags);
        CGEventPost(kCGHIDEventTap, down);
        CFRelease(down);
    }
    usleep(18000);
    CGEventRef up = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)keycode, false);
    if (up) {
        if (flags != 0) CGEventSetFlags(up, (CGEventFlags)flags);
        CGEventPost(kCGHIDEventTap, up);
        CFRelease(up);
    }
}

void opsdeck_release_modifiers(void) {
    static const CGKeyCode modKeys[] = {0x37, 0x36, 0x38, 0x3C, 0x3A, 0x3D, 0x3B, 0x3E};
    for (size_t i = 0; i < sizeof(modKeys) / sizeof(modKeys[0]); i++) {
        CGEventRef up = CGEventCreateKeyboardEvent(NULL, modKeys[i], false);
        if (up) {
            CGEventSetFlags(up, 0);
            CGEventPost(kCGHIDEventTap, up);
            CFRelease(up);
        }
    }
}

void opsdeck_type_utf16(const uint16_t *units, int len) {
    if (!units || len <= 0) return;
    int i = 0;
    while (i < len) {
        if (units[i] == 0x000A) {
            opsdeck_key_chord(0x24, 0); // Return
            usleep(10000);
            i++;
            continue;
        }
        int chunk = 0;
        UniChar buf[16];
        while (i < len && chunk < 16 && units[i] != 0x000A) {
            buf[chunk++] = (UniChar)units[i++];
        }
        if (chunk > 0) {
            CGEventRef down = CGEventCreateKeyboardEvent(NULL, 0, true);
            CGEventRef up = CGEventCreateKeyboardEvent(NULL, 0, false);
            if (down) {
                CGEventKeyboardSetUnicodeString(down, (UniCharCount)chunk, buf);
                CGEventPost(kCGHIDEventTap, down);
                CFRelease(down);
            }
            if (up) {
                CGEventKeyboardSetUnicodeString(up, (UniCharCount)chunk, buf);
                CGEventPost(kCGHIDEventTap, up);
                CFRelease(up);
            }
            usleep(6000);
        }
    }
}

#endif
