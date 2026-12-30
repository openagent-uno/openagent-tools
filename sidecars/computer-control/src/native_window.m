// Native primitives for observing and operating one window in the background.
//
// Policy lives in Rust (window_control.rs, outline.rs, steps.rs). This file only
// reads elements and submits one operation at a time. It never activates an
// application, except for the explicit "activate" operation.
#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>
#import <Carbon/Carbon.h>
#import <ApplicationServices/ApplicationServices.h>
#import <sys/sysctl.h>

typedef struct { void *context; BOOL (*cancelled)(void *); NSTimeInterval deadline; } OWRequest;
static NSTimeInterval OWNow(void) { return NSProcessInfo.processInfo.systemUptime; }
static BOOL OWStop(OWRequest r) { return (r.cancelled && r.cancelled(r.context)) || OWNow() >= r.deadline; }
static float OWTimeout(OWRequest r, double maximum) { return (float)MAX(0.02, MIN(maximum, r.deadline - OWNow())); }
// A boxed comparison is a number in JSON, and so is every BOOL on Intel.
#define OWFlag(condition) ((condition) ? @YES : @NO)
static NSDictionary *OWError(NSString *code, NSString *message) { return @{@"error": @{@"code": code, @"message": message}}; }
static NSDictionary *OWUncertain(NSString *code, NSString *message, NSString *sent) { return @{@"error": @{@"code": code, @"message": message, @"sent": sent}}; }

@interface OWSession : NSObject
@property uint32_t windowID; @property pid_t pid; @property double started; @property NSUInteger epoch;
@property id app; @property id window; @property NSString *binding;
@property NSMapTable *keys; @property NSMutableDictionary<NSNumber *, id> *elements; @property NSUInteger next;
@property NSTimeInterval used;
@end
@implementation OWSession @end
static NSMutableDictionary<NSString *, OWSession *> *OWSessions;
static NSUInteger OWEpoch;

static AXUIElementRef OWRef(id object) { return (__bridge AXUIElementRef)object; }
static BOOL OWIsElement(id object) { return object && CFGetTypeID((__bridge CFTypeRef)object) == AXUIElementGetTypeID(); }
static id OWGet(id element, NSString *name, AXError *status) {
    CFTypeRef value = NULL; AXError result = AXUIElementCopyAttributeValue(OWRef(element), (__bridge CFStringRef)name, &value);
    if (status) *status = result; return CFBridgingRelease(value);
}
static NSString *OWText(id value) {
    if ([value isKindOfClass:NSString.class]) return value;
    if ([value isKindOfClass:NSAttributedString.class]) return [value string];
    if ([value isKindOfClass:NSURL.class]) return [value absoluteString];
    return nil;
}
static BOOL OWSettable(id element, NSString *name) { Boolean result = false; return AXUIElementIsAttributeSettable(OWRef(element), (__bridge CFStringRef)name, &result) == kAXErrorSuccess && result; }
static NSArray<NSString *> *OWActions(id element) { CFArrayRef names = NULL; AXError status = AXUIElementCopyActionNames(OWRef(element), &names); NSArray *result = CFBridgingRelease(names); return status == kAXErrorSuccess && result ? result : @[]; }
static BOOL OWPoint(id value, CGPoint *point) { return value && CFGetTypeID((__bridge CFTypeRef)value) == AXValueGetTypeID() && AXValueGetValue((__bridge AXValueRef)value, kAXValueCGPointType, point); }
static BOOL OWSize(id value, CGSize *size) { return value && CFGetTypeID((__bridge CFTypeRef)value) == AXValueGetTypeID() && AXValueGetValue((__bridge AXValueRef)value, kAXValueCGSizeType, size); }
static BOOL OWFrame(id element, CGRect *frame) { CGPoint p; CGSize s; if (!OWPoint(OWGet(element, @"AXPosition", NULL), &p) || !OWSize(OWGet(element, @"AXSize", NULL), &s)) return NO; *frame = CGRectMake(p.x, p.y, s.width, s.height); return YES; }
static double OWStarted(pid_t pid) {
    struct kinfo_proc info; size_t size = sizeof(info); int path[] = {CTL_KERN, KERN_PROC, KERN_PROC_PID, pid};
    if (sysctl(path, 4, &info, &size, NULL, 0) != 0 || size == 0) return 0;
    return info.kp_proc.p_starttime.tv_sec + info.kp_proc.p_starttime.tv_usec / 1e6;
}
static BOOL OWSame(CGRect a, CGRect b) { return fabs(a.origin.x-b.origin.x) <= 1 && fabs(a.origin.y-b.origin.y) <= 1 && fabs(a.size.width-b.size.width) <= 1 && fabs(a.size.height-b.size.height) <= 1; }
static CGRect OWBounds(NSDictionary *window) { CGRect bounds = CGRectZero; CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)window[(id)kCGWindowBounds], &bounds); return bounds; }
static NSArray<NSDictionary *> *OWWindows(CGWindowListOption option, CGWindowID window) { return CFBridgingRelease(CGWindowListCopyWindowInfo(option, window)) ?: @[]; }
static NSString *OWAppName(pid_t pid) { return [NSRunningApplication runningApplicationWithProcessIdentifier:pid].localizedName ?: @""; }

static BOOL OWSameShape(CGRect a, CGRect b) { if (a.size.width < 1 || a.size.height < 1 || b.size.width < 1 || b.size.height < 1) return NO; double first = a.size.width / a.size.height, second = b.size.width / b.size.height; return fabs(first - second) <= 0.04 * MAX(first, second); }
static CGRect OWRect(NSArray<NSNumber *> *numbers) { return numbers.count == 4 ? CGRectMake(numbers[0].doubleValue, numbers[1].doubleValue, numbers[2].doubleValue, numbers[3].doubleValue) : CGRectZero; }
static NSArray *OWNumbers(CGRect rect) { return @[@(rect.origin.x), @(rect.origin.y), @(rect.size.width), @(rect.size.height)]; }
// An accessible title can include the owning app name and a profile. Preserve
// the entire window title. Never accept a generic prefix or infer the owner
// from page text. Only exact geometry can use this alternate spelling.
static BOOL OWTitleMatches(NSDictionary *element, NSString *title, BOOL reduced) {
    NSString *accessible = element[@"title"], *owner = element[@"owner"];
    if ([accessible isEqual:title]) return YES;
    if (reduced || !owner.length || !title.length || ![accessible hasPrefix:title]) return NO;
    NSString *decorated = [NSString stringWithFormat:@"%@ - %@", title, owner];
    if ([accessible isEqual:decorated]) return YES;
    NSString *profile = [decorated stringByAppendingString:@" - "];
    return accessible.length > profile.length && [accessible hasPrefix:profile];
}

// AX and the window server can omit different windows or list them in a
// different order. Only bind a unique pair. Never use a list position as proof.
static NSDictionary *OWMatch(NSNumber *number, NSArray<NSDictionary *> *ax, NSArray<NSDictionary *> *cg) {
    NSDictionary *wanted = nil;
    for (NSDictionary *window in cg) if ([window[@"number"] isEqual:number]) wanted = window;
    NSDictionary *missing = OWError(@"window_not_readable", @"The application exposes no readable element for this window. It may be minimised, on another desktop, or not support accessibility. Use a window image instead.");
    NSDictionary *ambiguous = OWError(@"window_ambiguous", @"These windows cannot be told apart. Move or rename one of them, then observe again.");
    if (!wanted) return missing;
    NSString *title = wanted[@"title"];
    CGRect frame = OWRect(wanted[@"frame"]);
    for (int reduced = 0; reduced < 2; reduced++) {
        // Without Screen Recording, titles may be unavailable. A unique
        // exact frame is sufficient, but a similar shape alone never is.
        if (reduced && !title.length) break;
        NSUInteger match = NSNotFound;
        for (NSUInteger i = 0; i < ax.count; i++) {
            CGRect candidate = OWRect(ax[i][@"frame"]);
            if (reduced) {
                if (frame.size.width >= candidate.size.width * 0.95 || frame.size.height >= candidate.size.height * 0.95 || !OWSameShape(candidate, frame)) continue;
            } else if (!OWSame(candidate, frame)) continue;
            if (title.length && !OWTitleMatches(ax[i], title, reduced)) continue;
            if (match != NSNotFound) return ambiguous;
            match = i;
        }
        if (match == NSNotFound) continue;
        // The inverse must also be unique. For example, AX may expose just
        // one of two windows occupying the same frame.
        CGRect candidate = OWRect(ax[match][@"frame"]);
        for (NSDictionary *window in cg) {
            if ([window[@"number"] isEqual:number]) continue;
            CGRect other = OWRect(window[@"frame"]);
            if (reduced ? !OWSameShape(other, candidate) : !OWSame(other, candidate)) continue;
            if (!title.length || ![window[@"title"] length] || OWTitleMatches(ax[match], window[@"title"], reduced)) return ambiguous;
        }
        return @{@"index": @(match), @"binding": reduced ? @"shape" : @"geometry"};
    }
    return missing;
}
// Find the accessibility element of a window through public attributes only.
static NSDictionary *OWBind(OWSession *session, NSDictionary *info, OWRequest request) {
    // Some applications expose their window tree only after AX is enabled.
    // Request it once, on the identified process, before resolving AXWindows.
    if (AXUIElementSetAttributeValue(OWRef(session.app), CFSTR("AXManualAccessibility"), kCFBooleanTrue) == kAXErrorSuccess) {
        NSTimeInterval until = OWNow() + 0.25;
        while (OWNow() < until && !OWStop(request)) usleep(10000);
    }
    if (OWStop(request)) return OWError(@"time_budget", @"The window could not be identified in time. Observe again.");
    AXError status; NSArray *windows = OWGet(session.app, @"AXWindows", &status);
    if (status == kAXErrorCannotComplete) return OWError(@"app_not_responding", @"The application did not answer in time. Wait, then observe again.");
    NSMutableArray *elements = [NSMutableArray new], *ax = [NSMutableArray new], *cg = [NSMutableArray new]; BOOL listed = NO;
    NSString *owner = OWAppName(session.pid);
    if (!owner.length) owner = OWText(info[(id)kCGWindowOwnerName]) ?: @"";
    for (id window in [windows isKindOfClass:NSArray.class] ? windows : @[]) {
        CGRect frame;
        if (OWStop(request)) return OWError(@"time_budget", @"The window could not be identified in time. Observe again.");
        if (!OWIsElement(window)) continue;
        AXUIElementSetMessagingTimeout(OWRef(window), OWTimeout(request, 0.5));
        if (!OWFrame(window, &frame)) continue;
        [elements addObject:window];
        [ax addObject:@{@"frame": OWNumbers(frame), @"owner": owner, @"title": OWText(OWGet(window, @"AXTitle", NULL)) ?: @""}];
    }
    for (NSDictionary *other in OWWindows(kCGWindowListOptionAll, kCGNullWindowID)) {
        if ([other[(id)kCGWindowOwnerPID] intValue] != session.pid || [other[(id)kCGWindowLayer] intValue] != [info[(id)kCGWindowLayer] intValue]) continue;
        if ([other[(id)kCGWindowNumber] unsignedIntValue] == session.windowID) listed = YES;
        [cg addObject:@{@"number": other[(id)kCGWindowNumber], @"frame": OWNumbers(OWBounds(other)), @"title": other[(id)kCGWindowName] ?: @""}];
    }
    if (!listed) return OWError(@"window_not_found", @"The window disappeared during observation. List windows again.");
    NSDictionary *match = OWMatch(@(session.windowID), ax, cg); if (match[@"error"]) return match;
    session.window = elements[[match[@"index"] unsignedIntegerValue]]; session.binding = match[@"binding"]; return nil;
}
static id OWSessionFor(NSDictionary *a, OWRequest request, NSDictionary **error, NSDictionary **window) {
    if (!OWSessions) OWSessions = [NSMutableDictionary new];
    uint32_t identifier = [a[@"window_id"] unsignedIntValue]; NSString *key = [NSString stringWithFormat:@"%@:%u", a[@"scope"] ?: @"", identifier];
    NSDictionary *info = OWWindows(kCGWindowListOptionIncludingWindow, identifier).firstObject;
    pid_t pid = [info[(id)kCGWindowOwnerPID] intValue];
    if (!info || [info[(id)kCGWindowNumber] unsignedIntValue] != identifier) { [OWSessions removeObjectForKey:key]; *error = OWError(@"window_not_found", @"This window no longer exists. List windows again."); return nil; }
    if ([a[@"pid"] isKindOfClass:NSNumber.class] && [a[@"pid"] intValue] != pid) { *error = OWError(@"window_not_found", @"This window_id now belongs to another process. List windows again."); return nil; }
    if (!AXIsProcessTrusted()) { *error = OWError(@"accessibility_permission_required", @""); return nil; }
    double started = OWStarted(pid); OWSession *session = OWSessions[key]; if (window) *window = info;
    if (session && (session.pid != pid || session.started != started)) session = nil;
    if (session) {
        AXUIElementSetMessagingTimeout(OWRef(session.app), OWTimeout(request, 0.5)); AXError status; OWGet(session.window, @"AXRole", &status);
        if (status == kAXErrorCannotComplete) { *error = OWError(@"app_not_responding", @"The application did not answer in time. Wait, then observe again."); return nil; }
        if (status != kAXErrorSuccess || session.elements.count > 20000) session = nil;
    }
    if (!session) {
        session = [OWSession new]; session.windowID = identifier; session.pid = pid; session.started = started; session.epoch = ++OWEpoch; session.next = 1;
        session.app = CFBridgingRelease(AXUIElementCreateApplication(pid)); session.keys = [NSMapTable strongToStrongObjectsMapTable]; session.elements = [NSMutableDictionary new];
        AXUIElementSetMessagingTimeout(OWRef(session.app), OWTimeout(request, 0.5));
        *error = OWBind(session, info, request);
        // AX and WindowServer publish title changes asynchronously. Retry only
        // a missing match, before input, with fresh lists and the same owner.
        if ([(*error)[@"error"][@"code"] isEqual:@"window_not_readable"] && !OWStop(request)) {
            usleep(100000);
            if (!OWStop(request) && OWStarted(pid) == started) *error = OWBind(session, info, request);
        }
        if (*error) { [OWSessions removeObjectForKey:key]; return nil; }
        if (OWSessions.count >= 32) { NSString *oldest = nil; for (NSString *name in OWSessions) if (!oldest || OWSessions[name].used < OWSessions[oldest].used) oldest = name; [OWSessions removeObjectForKey:oldest]; }
        OWSessions[key] = session;
    }
    session.used = OWNow(); return session;
}
static NSNumber *OWKey(OWSession *session, id element) {
    NSNumber *key = [session.keys objectForKey:element];
    if (!key) { key = @(session.next++); [session.keys setObject:key forKey:element]; session.elements[key] = element; }
    return key;
}

static NSArray *OWNames(void) { static NSArray *names; static dispatch_once_t once; dispatch_once(&once, ^{ names = @[@"AXRole", @"AXSubrole", @"AXTitle", @"AXDescription", @"AXValue", @"AXEnabled", @"AXFocused", @"AXSelected", @"AXExpanded", @"AXPosition", @"AXSize", @"AXChildren", @"AXIdentifier", @"AXPlaceholderValue", @"AXTitleUIElement", @"AXSelectedTextRange", @"AXVisibleRows", @"AXVisibleChildren", @"AXHelp"]; }); return names; }
enum { OWRole, OWSubrole, OWTitle, OWDescription, OWValue, OWEnabled, OWFocused, OWSelected, OWExpanded, OWPosition, OWSizeIndex, OWChildren, OWIdentifier, OWPlaceholder, OWTitleElement, OWSelection, OWVisibleRows, OWVisibleChildren, OWHelp };
static NSArray *OWRead(id element, AXError *status) {
    CFArrayRef values = NULL; *status = AXUIElementCopyMultipleAttributeValues(OWRef(element), (__bridge CFArrayRef)OWNames(), 0, &values);
    NSArray *result = CFBridgingRelease(values); return result.count == OWNames().count ? result : nil;
}
static id OWAt(NSArray *values, NSUInteger index) { id value = values[index]; if (value == NSNull.null) return nil; if (CFGetTypeID((__bridge CFTypeRef)value) == AXValueGetTypeID() && AXValueGetType((__bridge AXValueRef)value) == kAXValueAXErrorType) return nil; return value; }
static BOOL OWTrue(NSArray *values, NSUInteger index) { id value = OWAt(values, index); return [value isKindOfClass:NSNumber.class] && [value boolValue]; }
static NSMutableDictionary *OWDescribe(NSArray *values, NSUInteger limit) {
    NSString *role = OWText(OWAt(values, OWRole)) ?: @"AXUnknown", *subrole = OWText(OWAt(values, OWSubrole)) ?: @"";
    BOOL secure = [role isEqual:@"AXSecureTextField"] || [subrole isEqual:@"AXSecureTextField"];
    NSMutableDictionary *node = [@{@"role": role, @"subrole": subrole} mutableCopy];
    NSString *label = OWText(OWAt(values, OWTitle)); if (!label.length) label = OWText(OWAt(values, OWDescription));
    id caption = OWAt(values, OWTitleElement); if (!label.length && OWIsElement(caption)) { label = OWText(OWGet(caption, @"AXValue", NULL)); if (!label.length) label = OWText(OWGet(caption, @"AXTitle", NULL)); }
    if (!label.length) label = OWText(OWAt(values, OWPlaceholder)); if (!label.length) label = OWText(OWAt(values, OWHelp));
    if (label.length) node[@"label"] = label.length > 2000 ? [label substringToIndex:[label rangeOfComposedCharacterSequenceAtIndex:2000].location] : label;
    NSString *identifier = OWText(OWAt(values, OWIdentifier)); if (identifier.length && identifier.length < 200 && ![identifier hasPrefix:@"_NS:"]) node[@"identifier"] = identifier;
    id value = OWAt(values, OWValue);
    if (secure) node[@"secure"] = @YES;
    else if ([value isKindOfClass:NSNumber.class]) { double number = [value doubleValue]; if (isfinite(number)) node[@"value"] = @{@"number": @(number)}; }
    else { NSString *text = OWText(value); if (text) { if (text.length > limit) { node[@"value_cut"] = @YES; text = [text substringToIndex:[text rangeOfComposedCharacterSequenceAtIndex:limit].location]; } node[@"value"] = @{@"text": text}; } }
    id enabled = OWAt(values, OWEnabled); if ([enabled isKindOfClass:NSNumber.class] && ![enabled boolValue]) node[@"disabled"] = @YES;
    if (OWTrue(values, OWFocused)) node[@"focused"] = @YES; if (OWTrue(values, OWSelected)) node[@"selected"] = @YES;
    id expanded = OWAt(values, OWExpanded); if ([expanded isKindOfClass:NSNumber.class]) node[@"expanded"] = OWFlag([expanded boolValue]);
    id range = OWAt(values, OWSelection); CFRange selected; if (node[@"focused"] && !secure && range && CFGetTypeID((__bridge CFTypeRef)range) == AXValueGetTypeID() && AXValueGetValue((__bridge AXValueRef)range, kAXValueCFRangeType, &selected) && selected.length > 0) node[@"selection"] = @(selected.length);
    return node;
}
static BOOL OWNeedsActions(NSString *role) { static NSSet *roles; static dispatch_once_t once; dispatch_once(&once, ^{ roles = [NSSet setWithArray:@[@"AXGroup", @"AXImage", @"AXCell", @"AXUnknown", @"AXLayoutItem", @"AXHandle"]]; }); return [roles containsObject:role]; }

@interface OWPending : NSObject @property id element; @property NSMutableDictionary *node; @property CGRect clip; @property NSMutableArray<OWPending *> *children; @property BOOL off; @end
@implementation OWPending @end
// Breadth first, so a limit keeps the whole window at less depth rather than
// one corner of it. Output is in reading order with parents first.
static NSDictionary *OWTree(NSDictionary *a, OWSession *session, NSDictionary *info, OWRequest request) {
    id root = session.window; if ([a[@"key"] isKindOfClass:NSNumber.class]) { root = session.elements[a[@"key"]]; if (!root) return OWError(@"element_not_found", @"This number was never shown for this window."); }
    BOOL everything = [a[@"include_offscreen"] boolValue]; NSUInteger limit = MIN((NSUInteger)8000, MAX((NSUInteger)1, [a[@"max_nodes"] unsignedIntegerValue])), textLimit = MAX((NSUInteger)100, [a[@"text_limit"] unsignedIntegerValue]), count = 0, unreadable = 0;
    // The application's own frame: the window server reports a reduced one while
    // the window is shown small, and everything would seem out of view.
    CGRect shown = OWBounds(info), windowFrame = shown; OWFrame(session.window, &windowFrame); OWPending *first = [OWPending new]; first.element = root; first.clip = windowFrame;
    NSMutableArray<OWPending *> *queue = [@[first] mutableCopy]; NSMutableSet *seen = [NSMutableSet setWithObject:root]; NSString *partial = nil;
    for (NSUInteger index = 0; index < queue.count; index++) {
        OWPending *item = queue[index]; queue[index] = (id)NSNull.null;
        if (count >= limit) { partial = @"size"; break; } if (OWStop(request)) { partial = @"time"; break; }
        AXUIElementSetMessagingTimeout(OWRef(item.element), OWTimeout(request, 0.4)); AXError status; NSArray *values = OWRead(item.element, &status);
        if (!values) {
            if (item == first) return status == kAXErrorInvalidUIElement ? OWError(@"element_gone", @"This element no longer exists. Observe the window again.") : OWError(@"app_not_responding", @"The application did not answer in time. Wait, then observe again.");
            unreadable++; if (status == kAXErrorCannotComplete && unreadable >= 3) { partial = @"unresponsive"; break; } continue;
        }
        NSMutableDictionary *node = OWDescribe(values, textLimit); NSString *role = node[@"role"]; CGPoint p; CGSize s; CGRect clip = item.clip; BOOL framed = OWPoint(OWAt(values, OWPosition), &p) && OWSize(OWAt(values, OWSizeIndex), &s);
        BOOL area = [role isEqual:@"AXScrollArea"], menu = [role isEqual:@"AXMenu"] || [role isEqual:@"AXMenuItem"];
        if (framed && item != first && !menu) {
            CGRect frame = CGRectMake(p.x, p.y, s.width, s.height); BOOL empty = s.width < 2 || s.height < 2, outside = !empty && !CGRectIntersectsRect(frame, clip);
            if (outside && !everything) { item.off = YES; continue; }
            if (outside) node[@"offscreen"] = @YES;
            if (empty && !everything && ![OWAt(values, OWChildren) count]) continue;
            if (area && !outside && !empty) clip = CGRectIntersection(clip, frame);
        }
        node[@"key"] = OWKey(session, item.element); item.node = node; item.children = [NSMutableArray new]; count++;
        if (OWNeedsActions(role)) { NSArray *actions = OWActions(item.element); if (actions.count) node[@"actions"] = actions; }
        NSArray *children = OWAt(values, OWChildren); if (![children isKindOfClass:NSArray.class]) children = @[];
        // A closed menu is not on screen: its items belong to the choose action.
        if ([role isEqual:@"AXPopUpButton"] || [role isEqual:@"AXMenuButton"]) { NSMutableArray *open = [NSMutableArray new]; for (id child in children) { CGRect frame; if (OWIsElement(child) && OWFrame(child, &frame) && frame.size.width > 1 && frame.size.height > 1) [open addObject:child]; } children = open; }
        NSArray *rows = OWAt(values, OWVisibleRows), *visible = OWAt(values, OWVisibleChildren); NSUInteger outside = 0;
        if (!everything && [rows isKindOfClass:NSArray.class] && rows.count && [@[@"AXTable", @"AXOutline"] containsObject:role]) {
            CFIndex total = 0; AXUIElementGetAttributeValueCount(OWRef(item.element), kAXRowsAttribute, &total); outside = MAX(0, total - (CFIndex)rows.count);
            NSMutableArray *kept = [NSMutableArray new]; id header = OWGet(item.element, @"AXHeader", NULL); if (OWIsElement(header)) [kept addObject:header]; [kept addObjectsFromArray:rows]; children = kept;
        } else if (!everything && [role isEqual:@"AXList"] && [visible isKindOfClass:NSArray.class] && visible.count && visible.count < children.count) { outside = children.count - visible.count; children = visible; }
        if (outside) node[@"outside"] = @(outside);
        for (id child in children) if (OWIsElement(child) && ![seen containsObject:child]) { [seen addObject:child]; OWPending *next = [OWPending new]; next.element = child; next.clip = clip; [item.children addObject:next]; [queue addObject:next]; }
    }
    NSMutableArray *nodes = [NSMutableArray new], *stack = [NSMutableArray new]; if (first.node) [stack addObject:@[first, NSNull.null]];
    while (stack.count) {
        NSArray *entry = stack.lastObject; [stack removeLastObject]; OWPending *item = entry[0]; NSUInteger outside = [item.node[@"outside"] unsignedIntegerValue];
        for (OWPending *child in item.children) if (child.off) outside++;
        if (outside) item.node[@"outside"] = @(outside); if (entry[1] != NSNull.null) item.node[@"parent"] = entry[1];
        NSNumber *position = @(nodes.count); [nodes addObject:item.node];
        for (OWPending *child in item.children.reverseObjectEnumerator) if (child.node) [stack addObject:@[child, position]];
    }
    id focused = OWGet(session.app, @"AXFocusedWindow", NULL);
    return @{@"epoch": @(session.epoch), @"pid": @(session.pid), @"app": OWAppName(session.pid), @"title": OWText(OWGet(session.window, @"AXTitle", NULL)) ?: @"", @"width": @(windowFrame.size.width), @"height": @(windowFrame.size.height), @"binding": session.binding, @"reduced": OWFlag(shown.size.width < windowFrame.size.width * 0.95 && shown.size.height < windowFrame.size.height * 0.95),
        @"minimized": OWFlag([OWGet(session.window, @"AXMinimized", NULL) isEqual:@YES]), @"on_screen": OWFlag([info[(id)kCGWindowIsOnscreen] boolValue]), @"key_window": OWFlag(OWIsElement(focused) && [focused isEqual:session.window]), @"frontmost": OWFlag(NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier == session.pid), @"nodes": nodes, @"partial": partial ?: NSNull.null, @"unreadable": @(unreadable)};
}
static BOOL OWKeyWindow(OWSession *session) { id window = OWGet(session.app, @"AXFocusedWindow", NULL); return OWIsElement(window) && [window isEqual:session.window]; }
static BOOL OWOwned(OWSession *session, id element) { if ([element isEqual:session.window]) return YES; id window = OWGet(element, @"AXWindow", NULL); return OWIsElement(window) && [window isEqual:session.window]; }
static NSDictionary *OWElement(OWSession *session, id element, NSUInteger limit) {
    AXError status; NSArray *values = OWRead(element, &status);
    if (!values) return status == kAXErrorCannotComplete ? OWError(@"app_not_responding", @"The application did not answer in time. Nothing was sent.") : OWError(@"element_gone", @"This element no longer exists. Observe the window again.");
    NSMutableDictionary *node = OWDescribe(values, limit); node[@"key"] = OWKey(session, element); node[@"actions"] = OWActions(element);
    NSMutableArray *settable = [NSMutableArray new]; for (NSString *name in @[@"AXValue", @"AXSelectedText", @"AXSelectedTextRange", @"AXFocused", @"AXSelected", @"AXExpanded"]) if (OWSettable(element, name)) [settable addObject:name]; node[@"settable"] = settable;
    id minimum = OWGet(element, @"AXMinValue", NULL), maximum = OWGet(element, @"AXMaxValue", NULL); if ([minimum isKindOfClass:NSNumber.class] && [maximum isKindOfClass:NSNumber.class]) { node[@"minimum"] = minimum; node[@"maximum"] = maximum; }
    CGPoint p; CGSize s; CGRect window; if (OWPoint(OWAt(values, OWPosition), &p) && OWSize(OWAt(values, OWSizeIndex), &s) && OWFrame(session.window, &window)) node[@"frame"] = @[@(p.x-window.origin.x), @(p.y-window.origin.y), @(s.width), @(s.height)];
    node[@"key_window"] = OWFlag(OWKeyWindow(session)); return node;
}
static NSDictionary *OWStatus(AXError status) {
    if (status == kAXErrorSuccess) return @{@"status": @"accepted"};
    // The application may have performed it and be busy, for example with a dialog.
    if (status == kAXErrorCannotComplete) return @{@"status": @"no_reply"};
    if (status == kAXErrorInvalidUIElement) return OWError(@"element_gone", @"This element disappeared before the action. Observe the window again.");
    if (status == kAXErrorActionUnsupported || status == kAXErrorAttributeUnsupported || status == kAXErrorNotImplemented) return OWError(@"action_not_offered", @"The application refused this action on this element.");
    return OWError(@"operation_failed", [NSString stringWithFormat:@"The application rejected the action (accessibility error %d).", status]);
}
// Keyboard events go to whatever has the focus inside the application, so the
// exact window and element are checked before every event.
static NSDictionary *OWFocusProblem(OWSession *session, id element) {
    if (!OWKeyWindow(session)) return OWError(@"needs_foreground", @"Another window of this application receives its keyboard input. Use set_value or type with an element, or repeat with route foreground.");
    if (!element) return nil; id focused = OWGet(session.app, @"AXFocusedUIElement", NULL);
    for (int depth = 0; OWIsElement(focused) && depth < 6; depth++) { if ([focused isEqual:element]) return nil; focused = OWGet(focused, @"AXParent", NULL); }
    return OWError(@"needs_foreground", @"This element could not take the keyboard focus inside its application. Repeat with route foreground.");
}
// Shared by the window and snapshot input paths. Menu equivalents can
// insert, erase or submit a secret just as direct keyboard input can.
NSDictionary *oa_window_input_refusal(AXUIElementRef app, NSDictionary *key) {
    if ([key[@"code"] unsignedShortValue] == kVK_Tab && ![key[@"cmd"] boolValue] && ![key[@"alt"] boolValue] && ![key[@"ctrl"] boolValue]) return nil;
    AXError status;
    id focused = OWGet((__bridge id)app, @"AXFocusedUIElement", &status);
    if (status == kAXErrorNoValue) return nil;
    NSDictionary *unknown = OWError(@"needs_foreground", @"Cannot verify the focused element. Observe the window again.");
    if (!OWIsElement(focused)) return unknown;
    AXUIElementSetMessagingTimeout(OWRef(focused), 0.25);
    for (NSString *attribute in @[@"AXRole", @"AXSubrole"]) {
        NSString *role = OWText(OWGet(focused, attribute, &status));
        if ([role isEqual:@"AXSecureTextField"]) return OWError(@"secure_field", @"A password field has the keyboard focus. The person at this computer has to fill it in.");
        if (!role && !([attribute isEqual:@"AXSubrole"] && (status == kAXErrorNoValue || status == kAXErrorAttributeUnsupported))) return unknown;
    }
    return nil;
}
static void OWPostKey(pid_t pid, CGKeyCode code, CGEventFlags flags, NSString *text) {
    CGEventSourceRef source = CGEventSourceCreate(kCGEventSourceStatePrivate);
    for (int down = 1; down >= 0; down--) { CGEventRef event = CGEventCreateKeyboardEvent(source, code, down); if (!event) continue; CGEventSetFlags(event, flags); if (text.length) { UniChar characters[32]; NSUInteger length = MIN((NSUInteger)32, text.length); [text getCharacters:characters range:NSMakeRange(0, length)]; CGEventKeyboardSetUnicodeString(event, length, characters); } CGEventPostToPid(pid, event); CFRelease(event); }
    if (source) CFRelease(source);
}
static NSDictionary *OWType(NSDictionary *a, OWSession *session, id element, OWRequest request) {
    NSUInteger sent = 0;
    for (NSDictionary *part in a[@"parts"]) {
        NSDictionary *problem = OWStop(request) ? OWError(@"time_budget", @"Typing stopped at the time limit.") : OWFocusProblem(session, element) ?: oa_window_input_refusal(OWRef(session.app), nil);
        if (problem) return sent ? OWUncertain(problem[@"error"][@"code"], [NSString stringWithFormat:@"Typing stopped after %lu characters because the focus or the time limit changed. Read the field before continuing.", (unsigned long)sent], @"partial") : problem;
        NSString *text = part[@"text"]; if (text) { OWPostKey(session.pid, 0, 0, text); sent += text.length; } else { OWPostKey(session.pid, [part[@"code"] unsignedShortValue], 0, nil); sent++; }
        usleep(2000);
    }
    return @{@"status": @"posted"};
}
static NSString *OWMenuTitle(NSString *title) { return [[title stringByReplacingOccurrencesOfString:@"..." withString:@"…"] stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceCharacterSet]; }
static NSArray *OWMenuItems(id parent) {
    NSArray *children = OWGet(parent, @"AXChildren", NULL); if (![children isKindOfClass:NSArray.class]) return @[];
    // A menu bar item or a menu item holds its items inside one AXMenu.
    if (children.count == 1 && [OWText(OWGet(children[0], @"AXRole", NULL)) isEqual:@"AXMenu"]) { NSArray *items = OWGet(children[0], @"AXChildren", NULL); return [items isKindOfClass:NSArray.class] ? items : @[]; }
    return children;
}
static NSDictionary *OWMenu(NSArray<NSString *> *path, OWSession *session, OWRequest request) {
    id item = OWGet(session.app, @"AXMenuBar", NULL); if (!OWIsElement(item)) return OWError(@"menu_item_not_found", @"This application has no menu bar.");
    for (NSString *wanted in path) {
        id found = nil; NSMutableArray *titles = [NSMutableArray new];
        for (id candidate in OWMenuItems(item)) { if (OWStop(request)) return OWError(@"time_budget", @"The menu could not be read in time. Nothing was sent."); NSString *title = OWText(OWGet(candidate, @"AXTitle", NULL)); if (!title.length) continue; if (titles.count < 40) [titles addObject:title]; if (!found && [OWMenuTitle(title) caseInsensitiveCompare:OWMenuTitle(wanted)] == NSOrderedSame) found = candidate; }
        if (!found) return OWError(@"menu_item_not_found", [NSString stringWithFormat:@"'%@' is not in this menu. Available: %@.", wanted, [titles componentsJoinedByString:@", "]]);
        item = found;
    }
    if ([OWGet(item, @"AXEnabled", NULL) isEqual:@NO]) return OWError(@"element_disabled", @"This menu item is disabled now.");
    if (OWMenuItems(item).count) return OWError(@"invalid_arguments", @"This menu item opens a submenu; add the item to choose at the end of path.");
    if (!OWKeyWindow(session)) return OWError(@"needs_foreground", @"This menu would act on another window of the application. Repeat with route foreground.");
    NSDictionary *problem = oa_window_input_refusal(OWRef(session.app), nil);
    if (problem) return problem;
    AXUIElementSetMessagingTimeout(OWRef(item), OWTimeout(request, 1.5)); return OWStatus(AXUIElementPerformAction(OWRef(item), kAXPressAction));
}
// Look for the shortcut among the application's own menu commands: key events
// sent to one process skip the menu on some macOS versions.
static id OWShortcut(NSString *key, NSUInteger modifiers, OWSession *session, OWRequest request, BOOL *ambiguous) {
    id bar = OWGet(session.app, @"AXMenuBar", NULL), match = nil; if (!OWIsElement(bar)) return nil;
    NSMutableArray *queue = [@[bar] mutableCopy]; NSArray *names = @[@"AXMenuItemCmdChar", @"AXMenuItemCmdModifiers", @"AXEnabled", @"AXChildren"];
    for (NSUInteger index = 0; index < queue.count && index < 3000; index++) {
        if (OWStop(request)) return nil; CFArrayRef raw = NULL; AXUIElementCopyMultipleAttributeValues(OWRef(queue[index]), (__bridge CFArrayRef)names, 0, &raw); NSArray *values = CFBridgingRelease(raw); if (values.count != 4) continue;
        NSString *character = OWText(OWAt(values, 0)); id flags = OWAt(values, 1), children = OWAt(values, 3);
        if (character.length && [character caseInsensitiveCompare:key] == NSOrderedSame && [flags isKindOfClass:NSNumber.class] && [flags unsignedIntegerValue] == modifiers && OWTrue(values, 2)) { if (match) { *ambiguous = YES; return nil; } match = queue[index]; }
        if ([children isKindOfClass:NSArray.class]) for (id child in children) if (OWIsElement(child)) [queue addObject:child];
    }
    return match;
}
static NSDictionary *OWKeyPress(NSDictionary *a, OWSession *session, id element, OWRequest request) {
    NSDictionary *problem = OWFocusProblem(session, element); if (problem) return problem;
    BOOL cmd = [a[@"cmd"] boolValue], shift = [a[@"shift"] boolValue], alt = [a[@"alt"] boolValue], ctrl = [a[@"ctrl"] boolValue]; NSString *menuKey = a[@"menu_key"];
    problem = oa_window_input_refusal(OWRef(session.app), a);
    if (problem) return problem;
    if (cmd && menuKey.length) {
        BOOL ambiguous = NO; NSUInteger modifiers = (shift ? kAXMenuItemModifierShift : 0) | (alt ? kAXMenuItemModifierOption : 0) | (ctrl ? kAXMenuItemModifierControl : 0); id item = OWShortcut(menuKey, modifiers, session, request, &ambiguous);
        if (OWStop(request)) return OWError(@"time_budget", @"The application's shortcuts could not be read in time. Nothing was sent.");
        // Looking up a shortcut may have taken long enough for focus to change.
        problem = OWFocusProblem(session, element) ?: oa_window_input_refusal(OWRef(session.app), a);
        if (problem) return problem;
        if (item && !ambiguous) { AXUIElementSetMessagingTimeout(OWRef(item), OWTimeout(request, 1.5)); NSMutableDictionary *result = [OWStatus(AXUIElementPerformAction(OWRef(item), kAXPressAction)) mutableCopy]; result[@"menu"] = @YES; return result; }
    }
    CGEventFlags flags = (cmd ? kCGEventFlagMaskCommand : 0) | (shift ? kCGEventFlagMaskShift : 0) | (alt ? kCGEventFlagMaskAlternate : 0) | (ctrl ? kCGEventFlagMaskControl : 0);
    OWPostKey(session.pid, [a[@"code"] unsignedShortValue], flags, a[@"characters"]); return @{@"status": @"posted"};
}
static CGEventRef OWMouse(CGEventType type, CGPoint local, CGMouseButton button, NSUInteger count, OWSession *session) {
    // The event carries the window number, so its location is relative to that window.
    NSPoint location = NSMakePoint(local.x, CGRectGetHeight(CGDisplayBounds(CGMainDisplayID())) - local.y);
    NSEvent *native = [NSEvent mouseEventWithType:(NSEventType)type location:location modifierFlags:0 timestamp:NSProcessInfo.processInfo.systemUptime windowNumber:session.windowID context:nil eventNumber:0 clickCount:count pressure:(type == kCGEventLeftMouseDown || type == kCGEventLeftMouseDragged) ? 1 : 0];
    CGEventRef event = native.CGEvent ? CGEventCreateCopy(native.CGEvent) : NULL; if (!event) return NULL;
    CGEventSetIntegerValueField(event, kCGMouseEventButtonNumber, button); CGEventSetIntegerValueField(event, kCGMouseEventClickState, count); CGEventSetIntegerValueField(event, kCGMouseEventWindowUnderMousePointer, session.windowID); CGEventSetIntegerValueField(event, kCGMouseEventWindowUnderMousePointerThatCanHandleThisEvent, session.windowID); CGEventSetIntegerValueField(event, kCGEventTargetUnixProcessID, session.pid); return event;
}
static BOOL OWPostMouse(CGEventType type, CGPoint point, CGMouseButton button, NSUInteger count, OWSession *session) { CGEventRef event = OWMouse(type, point, button, count, session); if (!event) return NO; CGEventPostToPid(session.pid, event); CFRelease(event); return YES; }
static NSDictionary *OWPointer(NSDictionary *a, OWSession *session, OWRequest request) {
    CGPoint from = CGPointMake([a[@"x"] doubleValue], [a[@"y"] doubleValue]); BOOL right = [a[@"button"] isEqual:@"right"], middle = [a[@"button"] isEqual:@"middle"]; CGMouseButton button = right ? kCGMouseButtonRight : middle ? kCGMouseButtonCenter : kCGMouseButtonLeft;
    CGEventType down = right ? kCGEventRightMouseDown : middle ? kCGEventOtherMouseDown : kCGEventLeftMouseDown, up = right ? kCGEventRightMouseUp : middle ? kCGEventOtherMouseUp : kCGEventLeftMouseUp, move = right ? kCGEventRightMouseDragged : middle ? kCGEventOtherMouseDragged : kCGEventLeftMouseDragged;
    NSArray *to = a[@"to"]; NSUInteger count = MAX((NSUInteger)1, [a[@"count"] unsignedIntegerValue]);
    for (NSUInteger index = 1; index <= count; index++) {
        if (!OWPostMouse(down, from, button, index, session)) return OWError(@"operation_failed", @"The mouse event could not be created. Nothing was sent.");
        if (to) { CGPoint end = CGPointMake([to[0] doubleValue], [to[1] doubleValue]); for (int step = 1; step <= 8; step++) { usleep(8000); OWPostMouse(move, CGPointMake(from.x+(end.x-from.x)*step/8, from.y+(end.y-from.y)*step/8), button, index, session); } from = end; }
        usleep(15000); OWPostMouse(up, from, button, index, session);
    }
    return @{@"status": @"posted"};
}
static NSDictionary *OWWheel(NSDictionary *a, OWSession *session) {
    int dx = [a[@"dx"] intValue], dy = [a[@"dy"] intValue]; CGEventRef source = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, -dy, -dx), event = OWMouse(kCGEventMouseMoved, CGPointMake([a[@"x"] doubleValue], [a[@"y"] doubleValue]), kCGMouseButtonLeft, 0, session);
    if (!source || !event) { if (source) CFRelease(source); if (event) CFRelease(event); return OWError(@"operation_failed", @"The scroll event could not be created. Nothing was sent."); }
    CGEventSetType(event, kCGEventScrollWheel); CGEventField fields[] = {kCGScrollWheelEventDeltaAxis1, kCGScrollWheelEventDeltaAxis2, kCGScrollWheelEventFixedPtDeltaAxis1, kCGScrollWheelEventFixedPtDeltaAxis2, kCGScrollWheelEventPointDeltaAxis1, kCGScrollWheelEventPointDeltaAxis2, kCGScrollWheelEventIsContinuous};
    for (NSUInteger i = 0; i < sizeof(fields)/sizeof(fields[0]); i++) CGEventSetIntegerValueField(event, fields[i], CGEventGetIntegerValueField(source, fields[i])); CFRelease(source); CGEventPostToPid(session.pid, event); CFRelease(event); return @{@"status": @"posted"};
}
// Nearest scroll area around an element, or the largest one in the window.
static NSDictionary *OWScrollInfo(NSDictionary *a, OWSession *session, id element, OWRequest request) {
    NSString *barName = [a[@"horizontal"] boolValue] ? @"AXHorizontalScrollBar" : @"AXVerticalScrollBar"; id area = nil; CGRect window; if (!OWFrame(session.window, &window)) return OWError(@"window_not_readable", @"The window geometry cannot be read.");
    if (element) { id current = element; for (int depth = 0; OWIsElement(current) && depth < 40 && !OWStop(request); depth++) { if ([OWText(OWGet(current, @"AXRole", NULL)) isEqual:@"AXScrollArea"]) { area = current; break; } current = OWGet(current, @"AXParent", NULL); } }
    else { NSMutableArray *queue = [@[session.window] mutableCopy]; double best = 0; for (NSUInteger index = 0; index < queue.count && index < 400 && !OWStop(request); index++) { if ([OWText(OWGet(queue[index], @"AXRole", NULL)) isEqual:@"AXScrollArea"]) { CGRect frame; if (OWFrame(queue[index], &frame) && frame.size.width*frame.size.height > best) { best = frame.size.width*frame.size.height; area = queue[index]; } continue; } NSArray *children = OWGet(queue[index], @"AXChildren", NULL); if ([children isKindOfClass:NSArray.class]) for (id child in children) if (OWIsElement(child)) [queue addObject:child]; } }
    CGRect frame; NSMutableDictionary *result = [NSMutableDictionary new];
    if (!OWFrame(area ?: element ?: session.window, &frame)) return OWError(@"window_not_readable", @"The area to scroll has no readable position.");
    result[@"center"] = @[@(CGRectGetMidX(frame)-window.origin.x), @(CGRectGetMidY(frame)-window.origin.y)]; if (!area) return result;
    BOOL horizontal = [a[@"horizontal"] boolValue]; id bar = OWGet(area, barName, NULL); result[@"viewport"] = @(horizontal ? frame.size.width : frame.size.height); result[@"area"] = OWKey(session, area);
    if (OWIsElement(bar)) { id value = OWGet(bar, @"AXValue", NULL); if ([value isKindOfClass:NSNumber.class]) { result[@"value"] = value; result[@"bar"] = OWKey(session, bar); result[@"settable"] = OWFlag(OWSettable(bar, @"AXValue")); } }
    double content = 0; NSArray *contents = OWGet(area, @"AXContents", NULL); if (![contents isKindOfClass:NSArray.class]) contents = OWGet(area, @"AXChildren", NULL);
    for (id child in [contents isKindOfClass:NSArray.class] ? contents : @[]) { CGRect inner; if (OWIsElement(child) && ![OWText(OWGet(child, @"AXRole", NULL)) isEqual:@"AXScrollBar"] && OWFrame(child, &inner)) content = MAX(content, horizontal ? inner.size.width : inner.size.height); }
    result[@"content"] = @(content); return result;
}
static NSDictionary *OWChoose(NSDictionary *a, id element, OWRequest request) {
    AXUIElementSetMessagingTimeout(OWRef(element), OWTimeout(request, 0.3)); AXError status = AXUIElementPerformAction(OWRef(element), kAXPressAction); if (status != kAXErrorSuccess && status != kAXErrorCannotComplete) return OWStatus(status);
    id menu = nil, item = nil; NSMutableArray *titles = [NSMutableArray new]; NSTimeInterval until = MIN(request.deadline, OWNow() + 1.0);
    while (OWNow() < until && !item) { usleep(30000); NSArray *children = OWGet(element, @"AXChildren", NULL); for (id child in [children isKindOfClass:NSArray.class] ? children : @[]) if ([OWText(OWGet(child, @"AXRole", NULL)) isEqual:@"AXMenu"]) menu = child; if (!menu) continue; [titles removeAllObjects]; for (id candidate in OWGet(menu, @"AXChildren", NULL)) { NSString *title = OWText(OWGet(candidate, @"AXTitle", NULL)); if (!title.length) continue; if (titles.count < 40) [titles addObject:title]; if ([OWMenuTitle(title) caseInsensitiveCompare:OWMenuTitle(a[@"value"])] == NSOrderedSame) { item = candidate; break; } } if (titles.count) break; }
    if (!item) { if (menu) AXUIElementPerformAction(OWRef(menu), kAXCancelAction); return menu ? OWError(@"menu_item_not_found", [NSString stringWithFormat:@"'%@' is not in this list. Available: %@. The list was closed again.", a[@"value"], [titles componentsJoinedByString:@", "]]) : OWUncertain(@"outcome_unknown", @"The list was opened but could not be read. Observe the window; it may still be open.", @"unknown"); }
    AXUIElementSetMessagingTimeout(OWRef(item), OWTimeout(request, 1.0)); NSMutableDictionary *result = [OWStatus(AXUIElementPerformAction(OWRef(item), kAXPressAction)) mutableCopy]; if (result[@"error"]) AXUIElementPerformAction(OWRef(menu), kAXCancelAction); return result;
}
static NSDictionary *OWActivate(OWSession *session, OWRequest request) {
    NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:session.pid]; AXUIElementPerformAction(OWRef(session.window), kAXRaiseAction); AXUIElementSetAttributeValue(OWRef(session.window), kAXMainAttribute, kCFBooleanTrue); [app activateWithOptions:NSApplicationActivateIgnoringOtherApps];
    while (!OWStop(request)) { if (NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier == session.pid && OWKeyWindow(session)) return @{@"status": @"accepted"}; usleep(20000); }
    return OWUncertain(@"foreground_not_confirmed", @"macOS did not confirm that this window came to the front. No input was sent.", @"no");
}
static NSDictionary *OWList(NSDictionary *a, OWRequest request) {
    BOOL everything = [a[@"include_offscreen"] boolValue], trusted = AXIsProcessTrusted(), names = CGPreflightScreenCaptureAccess(); NSMutableArray *result = [NSMutableArray new]; NSMutableDictionary *titles = [NSMutableDictionary new]; BOOL truncated = NO; pid_t front = NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier;
    for (NSDictionary *info in OWWindows((everything ? kCGWindowListOptionAll : kCGWindowListOptionOnScreenOnly) | kCGWindowListExcludeDesktopElements, kCGNullWindowID)) {
        pid_t pid = [info[(id)kCGWindowOwnerPID] intValue];
        if (a[@"pid"] && [a[@"pid"] intValue] != pid) continue;
        CGRect bounds = OWBounds(info);
        if ([info[(id)kCGWindowLayer] intValue] != 0 || [info[(id)kCGWindowAlpha] doubleValue] <= 0 || bounds.size.width < 50 || bounds.size.height < 50) continue;
        NSString *title = info[(id)kCGWindowName];
        BOOL visible = [info[(id)kCGWindowIsOnscreen] boolValue];
        if (!visible && names && !title.length) continue;
        if (!names && trusted && !OWStop(request)) {
            NSMutableArray *open = titles[@(pid)];
            if (!open) {
                open = [NSMutableArray new];
                id app = CFBridgingRelease(AXUIElementCreateApplication(pid));
                AXUIElementSetMessagingTimeout(OWRef(app), OWTimeout(request, 0.2));
                NSArray *windows = OWGet(app, @"AXWindows", NULL);
                for (id window in [windows isKindOfClass:NSArray.class] ? windows : @[]) {
                    if (OWStop(request)) { truncated = YES; break; }
                    CGRect frame;
                    if (OWIsElement(window) && OWFrame(window, &frame)) [open addObject:@[[NSValue valueWithRect:NSRectFromCGRect(frame)], OWText(OWGet(window, @"AXTitle", NULL)) ?: @""]];
                }
                titles[@(pid)] = open;
            }
            // Never advertise one window's title for a same-frame sibling.
            title = nil;
            for (NSArray *entry in open) {
                if (!OWSame(NSRectToCGRect([entry[0] rectValue]), bounds)) continue;
                if (title && ![title isEqual:entry[1]]) { title = nil; break; }
                title = entry[1];
            }
        }
        if (result.count >= 200) { truncated = YES; break; }
        [result addObject:@{@"window_id": info[(id)kCGWindowNumber], @"pid": @(pid), @"app": info[(id)kCGWindowOwnerName] ?: OWAppName(pid), @"title": title ?: @"", @"width": @(bounds.size.width), @"height": @(bounds.size.height), @"on_screen": OWFlag(visible), @"front": OWFlag(pid == front)}];
    }
    return @{@"windows": result, @"truncated": OWFlag(truncated), @"titles_available": OWFlag(names || trusted)};
}
static NSDictionary *OWRun(NSDictionary *a, OWRequest request) {
    NSString *op = a[@"op"]; if ([op isEqual:@"list"]) return OWList(a, request); if ([op isEqual:@"front"]) return @{@"pid": @(NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier)};
    if ([op isEqual:@"match"]) return OWMatch(a[@"window_id"], a[@"ax"], a[@"cg"]);
    NSDictionary *error = nil, *info = nil; OWSession *session = OWSessionFor(a, request, &error, &info); if (!session) return error;
    if ([a[@"epoch"] isKindOfClass:NSNumber.class] && [a[@"epoch"] unsignedIntegerValue] != session.epoch) return OWError(@"observation_expired", @"The window was rebuilt since it was observed, so its numbers changed. Observe it again.");
    id element = nil; if ([a[@"key"] isKindOfClass:NSNumber.class]) {
        element = session.elements[a[@"key"]]; if (!element) return OWError(@"element_not_found", @"This number was never shown for this window."); AXUIElementSetMessagingTimeout(OWRef(element), OWTimeout(request, 0.5));
        AXError status; OWGet(element, @"AXRole", &status); if (status == kAXErrorInvalidUIElement) return OWError(@"element_gone", @"This element no longer exists. Observe the window again."); if (status == kAXErrorCannotComplete) return OWError(@"app_not_responding", @"The application did not answer in time. Nothing was sent.");
        if (!OWOwned(session, element) && ![OWText(OWGet(element, @"AXRole", NULL)) hasPrefix:@"AXMenu"]) return OWError(@"element_gone", @"This element is no longer part of this window. Observe the window again.");
    }
    if (OWStop(request)) return OWError(@"time_budget", @"The time limit ended before this step. Nothing was sent.");
    if ([op isEqual:@"tree"]) return OWTree(a, session, info, request);
    if ([op isEqual:@"element"]) return OWElement(session, element ?: session.window, MAX((NSUInteger)100, [a[@"text_limit"] unsignedIntegerValue]));
    if ([op isEqual:@"perform"]) { AXUIElementSetMessagingTimeout(OWRef(element), OWTimeout(request, 1.5)); return OWStatus(AXUIElementPerformAction(OWRef(element), (__bridge CFStringRef)a[@"action"])); }
    if ([op isEqual:@"set"]) {
        id value = a[@"value"]; CFTypeRef native = NULL; NSArray *range = a[@"range"]; if (range) { CFRange r = CFRangeMake([range[0] longValue], [range[1] longValue]); native = AXValueCreate(kAXValueCFRangeType, &r); } else native = CFBridgingRetain([a[@"flag"] isKindOfClass:NSNumber.class] ? ([a[@"flag"] boolValue] ? @YES : @NO) : value);
        AXUIElementSetMessagingTimeout(OWRef(element), OWTimeout(request, 1.0)); AXError status = AXUIElementSetAttributeValue(OWRef(element), (__bridge CFStringRef)a[@"attribute"], native); if (native) CFRelease(native); return OWStatus(status);
    }
    if ([op isEqual:@"focused"]) { NSDictionary *problem = OWFocusProblem(session, element); return problem ?: @{@"status": @"accepted"}; }
    if ([op isEqual:@"type"]) return OWType(a, session, element, request);
    if ([op isEqual:@"key"]) return OWKeyPress(a, session, element, request);
    if ([op isEqual:@"menu"]) return OWMenu(a[@"path"], session, request);
    if ([op isEqual:@"choose"]) return OWChoose(a, element, request);
    if ([op isEqual:@"pointer"]) return OWPointer(a, session, request);
    if ([op isEqual:@"wheel"]) return OWWheel(a, session);
    if ([op isEqual:@"scroll_info"]) return OWScrollInfo(a, session, element, request);
    if ([op isEqual:@"activate"]) return OWActivate(session, request);
    return OWError(@"invalid_arguments", @"Unknown native operation.");
}
char *oa_window_request(const char *json, void *context, BOOL (*cancelled)(void *), double budget_ms) {
    @autoreleasepool { @try {
        NSMutableDictionary *a = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:json length:strlen(json)] options:NSJSONReadingMutableContainers error:nil]; if (![a isKindOfClass:NSDictionary.class]) return NULL;
        // An absent optional argument may arrive as null.
        [a removeObjectsForKeys:[a allKeysForObject:NSNull.null]];
        OWRequest request = {context, cancelled, OWNow() + MAX(1, budget_ms) / 1000}; NSDictionary *result = OWRun(a, request);
        NSData *data = [NSJSONSerialization dataWithJSONObject:result options:0 error:nil]; return data ? strndup(data.bytes, data.length) : NULL;
    } @catch (NSException *exception) { return NULL; } }
}

// Each entry is code | shift << 8 | option << 9 | character << 16. The keyboard
// services must run on the main thread; without it the caller keeps US positions.
static NSUInteger OWReadLayout(uint64_t *output, NSUInteger capacity) {
    TISInputSourceRef source = TISCopyCurrentKeyboardLayoutInputSource(); CFDataRef data = source ? TISGetInputSourceProperty(source, kTISPropertyUnicodeKeyLayoutData) : NULL; NSUInteger count = 0;
    if (data) { const UCKeyboardLayout *layout = (const UCKeyboardLayout *)CFDataGetBytePtr(data); UInt32 states[] = {0, shiftKey >> 8, optionKey >> 8, (shiftKey | optionKey) >> 8};
        for (NSUInteger state = 0; state < 4; state++) for (UInt16 code = 0; code < 51; code++) { if (code == 36 || code == 48 || code == 49) continue; UInt32 dead = 0; UniChar characters[4]; UniCharCount length = 0;
            if (UCKeyTranslate(layout, code, kUCKeyActionDown, states[state], LMGetKbdType(), kUCKeyTranslateNoDeadKeysMask, &dead, 4, &length, characters) == noErr && length == 1 && characters[0] > 32 && count < capacity) output[count++] = code | (uint64_t)(state & 1) << 8 | (uint64_t)(state >> 1) << 9 | (uint64_t)characters[0] << 16; } }
    if (source) CFRelease(source); return count;
}
unsigned long oa_keyboard_layout(uint64_t *output, unsigned long capacity) {
    if (NSThread.isMainThread) return OWReadLayout(output, capacity);
    NSMutableData *buffer = [NSMutableData dataWithLength:capacity * sizeof(uint64_t)]; __block NSUInteger count = 0; dispatch_semaphore_t done = dispatch_semaphore_create(0);
    dispatch_async(dispatch_get_main_queue(), ^{ count = OWReadLayout(buffer.mutableBytes, capacity); dispatch_semaphore_signal(done); });
    if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 500 * NSEC_PER_MSEC))) return 0; memcpy(output, buffer.bytes, count * sizeof(uint64_t)); return count;
}
int oa_cursor_position(double *x, double *y) { CGEventRef event = CGEventCreate(NULL); if (!event) return -1; CGPoint point = CGEventGetLocation(event); CFRelease(event); *x = point.x; *y = point.y; return 0; }
// Scroll at the current pointer by real pixels, for the global input path.
int oa_global_scroll(int dx, int dy) { CGEventRef event = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, -dy, -dx); if (!event) return -1; CGEventPost(kCGHIDEventTap, event); CFRelease(event); return 0; }
char *oa_bundle_name(void) { @autoreleasepool { NSBundle *bundle = NSBundle.mainBundle; if (![bundle.bundlePath.pathExtension isEqual:@"app"]) return NULL; NSString *name = [bundle objectForInfoDictionaryKey:@"CFBundleDisplayName"] ?: [bundle objectForInfoDictionaryKey:@"CFBundleName"]; return name.length ? strdup(name.UTF8String) : NULL; } }
void oa_window_free(char *text) { free(text); }
