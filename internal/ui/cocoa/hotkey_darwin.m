//go:build darwin && cgo

#import <Carbon/Carbon.h>
#include "native.h"
#include "hotkey.h"

static const OSType fz_ui_signature = 'fzai';

static OSStatus fz_ui_hotkey_pressed(EventHandlerCallRef next, EventRef event, void *info) {
	@autoreleasepool { @try {
		EventHotKeyID id = {0};
		if (GetEventParameter(event, kEventParamDirectObject, typeEventHotKeyID, NULL, sizeof id, NULL, &id) != noErr ||
		    id.signature != fz_ui_signature)
			return eventNotHandledErr;
		CGEventRef cg = CopyEventCGEvent(event);
		int own = fz_ui_own_event(cg);
		if (cg) CFRelease(cg);
		fz_ui_go_hotkey(id.id, fz_ui_millis(GetEventTime(event)), own);
	FZ_UI_QUIET
	return noErr;
}

char *fz_ui_hotkey_new(uint32_t id, uint32_t code, uint32_t mods, void **key) {
	FZ_UI_TRY
		FZ_UI_MAIN
		static EventHandlerRef handler;
		if (!handler) {
			EventTypeSpec pressed = {kEventClassKeyboard, kEventHotKeyPressed};
			OSStatus s = InstallEventHandler(GetApplicationEventTarget(), fz_ui_hotkey_pressed, 1, &pressed, NULL, &handler);
			if (s != noErr) return fz_ui_error([NSString stringWithFormat:@"no shortcut handler: error %d", (int)s]);
		}
		EventHotKeyRef ref = NULL;
		// Exclusive, so a shortcut another app holds is refused instead of doing two things.
		OSStatus s = RegisterEventHotKey(code, mods, (EventHotKeyID){fz_ui_signature, id}, GetApplicationEventTarget(),
						 kEventHotKeyExclusive, &ref);
		if (s == eventHotKeyExistsErr) return fz_ui_error(@"another app has this shortcut");
		if (s != noErr || !ref) return fz_ui_error([NSString stringWithFormat:@"error %d", (int)s]);
		*key = ref;
	FZ_UI_CATCH
}

char *fz_ui_hotkey_free(void *key) {
	FZ_UI_TRY
		FZ_UI_MAIN
		OSStatus s = UnregisterEventHotKey(key);
		if (s != noErr) return fz_ui_error([NSString stringWithFormat:@"error %d", (int)s]);
	FZ_UI_CATCH
}

int fz_ui_hotkey_taken(uint32_t code, uint32_t mods) {
	@autoreleasepool { @try {
		CFArrayRef list = NULL;
		if (CopySymbolicHotKeys(&list) != noErr || !list) return 0;
		for (NSDictionary *k in (NSArray *)CFBridgingRelease(list)) {
			if ([k[(id)kHISymbolicHotKeyEnabled] boolValue] && [k[(id)kHISymbolicHotKeyCode] unsignedIntValue] == code &&
			    [k[(id)kHISymbolicHotKeyModifiers] unsignedIntValue] == mods)
				return 1;
		}
	FZ_UI_QUIET
	return 0;
}
