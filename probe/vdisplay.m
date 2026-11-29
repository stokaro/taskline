// Creates a HiDPI virtual display and keeps it while running.
// usage: vdisplay off|origin|mirror
#import <AppKit/AppKit.h>
#import <CoreGraphics/CoreGraphics.h>

@interface CGVirtualDisplayDescriptor : NSObject
@property(retain, nonatomic) dispatch_queue_t queue;
@property(retain, nonatomic) NSString *name;
@property(nonatomic) unsigned int maxPixelsHigh;
@property(nonatomic) unsigned int maxPixelsWide;
@property(nonatomic) CGSize sizeInMillimeters;
@property(nonatomic) unsigned int serialNum;
@property(nonatomic) unsigned int productID;
@property(nonatomic) unsigned int vendorID;
@property(copy, nonatomic) void (^terminationHandler)(id, id);
@end

@interface CGVirtualDisplayMode : NSObject
- (instancetype)initWithWidth:(unsigned int)width height:(unsigned int)height refreshRate:(double)refreshRate;
@end

@interface CGVirtualDisplaySettings : NSObject
@property(retain, nonatomic) NSArray *modes;
@property(nonatomic) unsigned int hiDPI;
@end

@interface CGVirtualDisplay : NSObject
@property(readonly, nonatomic) unsigned int displayID;
- (instancetype)initWithDescriptor:(CGVirtualDisplayDescriptor *)descriptor;
- (BOOL)applySettings:(CGVirtualDisplaySettings *)settings;
@end

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        NSString *mode = argc > 1 ? @(argv[1]) : @"origin";
        CGDirectDisplayID physical = CGMainDisplayID();
        CGVirtualDisplayDescriptor *descriptor = [CGVirtualDisplayDescriptor new];
        descriptor.queue = dispatch_get_main_queue();
        descriptor.name = @"Screenshots";
        descriptor.maxPixelsWide = 2880;
        descriptor.maxPixelsHigh = 1800;
        descriptor.sizeInMillimeters = CGSizeMake(330, 206);
        descriptor.serialNum = 1;
        descriptor.productID = 0x1234;
        descriptor.vendorID = 0x5678;
        descriptor.terminationHandler = ^(id a, id b) { NSLog(@"virtual display terminated"); };
        CGVirtualDisplay *display = [[CGVirtualDisplay alloc] initWithDescriptor:descriptor];
        if (!display) { fprintf(stderr, "no virtual display\n"); return 1; }
        CGVirtualDisplaySettings *settings = [CGVirtualDisplaySettings new];
        settings.hiDPI = 1;
        settings.modes = @[[[CGVirtualDisplayMode alloc] initWithWidth:1440 height:900 refreshRate:60]];
        if (![display applySettings:settings]) { fprintf(stderr, "applySettings failed\n"); return 1; }
        CGDirectDisplayID virtual = display.displayID;
        printf("virtual display %u, physical %u\n", virtual, physical);
        [[NSRunLoop mainRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:3]];
        CGDisplayConfigRef config;
        CGBeginDisplayConfiguration(&config);
        if ([mode isEqualToString:@"mirror"]) {
            CGConfigureDisplayMirrorOfDisplay(config, physical, virtual);
        } else {
            CGConfigureDisplayOrigin(config, virtual, 0, 0);
            CGConfigureDisplayOrigin(config, physical, 1440, 0);
        }
        CGError error = CGCompleteDisplayConfiguration(config, kCGConfigureForSession);
        printf("configure %s: %d\n", mode.UTF8String, error);
        [[NSRunLoop mainRunLoop] runUntilDate:[NSDate dateWithTimeIntervalSinceNow:3]];
        CGDisplayModeRef current = CGDisplayCopyDisplayMode(virtual);
        printf("virtual mode %zux%zu pixels %zux%zu, main %u\n", CGDisplayModeGetWidth(current),
            CGDisplayModeGetHeight(current), CGDisplayModeGetPixelWidth(current),
            CGDisplayModeGetPixelHeight(current), CGMainDisplayID());
        fflush(stdout);
        [[NSRunLoop mainRunLoop] run];
    }
    return 0;
}
