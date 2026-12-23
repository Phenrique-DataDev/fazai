//go:build darwin && cgo

#import <ApplicationServices/ApplicationServices.h>
#import <Carbon/Carbon.h>
#import <Foundation/Foundation.h>
#include <pthread.h>
#include "state_darwin.h"

// IsSecureEventInputEnabled is documented as not thread safe, and both the input backend and the
// watcher ask.
static pthread_mutex_t secure_mu = PTHREAD_MUTEX_INITIALIZER;

static bool is_true(id v) { return [v isKindOfClass:NSNumber.class] && [v boolValue]; }

fz_macinput_state fz_macinput_read(void) {
	// What stays if anything below throws: nothing allowed.
	fz_macinput_state s = {false, true, false, true};
	@autoreleasepool {
		@try {
			// NULL outside a GUI session.
			NSDictionary *d = CFBridgingRelease(CGSessionCopyCurrentDictionary());
			if (!d) return s;
			bool console = is_true(d[(__bridge NSString *)kCGSessionOnConsoleKey]) &&
				is_true(d[(__bridge NSString *)kCGSessionLoginDoneKey]);
			// Not in the headers: present and true while the lock screen is up, absent otherwise.
			// Anything that isn't a plain "false" counts as locked.
			id lock = d[@"CGSSessionScreenIsLocked"];
			bool locked = lock && !([lock isKindOfClass:NSNumber.class] && ![lock boolValue]);
			bool trusted = AXIsProcessTrusted();
			pthread_mutex_lock(&secure_mu);
			bool secure = IsSecureEventInputEnabled();
			pthread_mutex_unlock(&secure_mu);
			s = (fz_macinput_state){trusted, secure, console, locked};
		} @catch (id e) {
		}
	}
	return s;
}

bool fz_macinput_post_allowed(void) {
	@autoreleasepool {
		@try {
			return CGPreflightPostEventAccess();
		} @catch (id e) {
			return false;
		}
	}
}

bool fz_macinput_listen_allowed(void) {
	@autoreleasepool {
		@try {
			return CGPreflightListenEventAccess();
		} @catch (id e) {
			return false;
		}
	}
}
