//go:build darwin && cgo && !crosscheck

package secrets

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>

static CFStringRef tl_string(const char *s) {
	return CFStringCreateWithCString(kCFAllocatorDefault, s, kCFStringEncodingUTF8);
}

// tl_query returns the attributes that name one generic password item:
// its service and account, in kc when it is set. A query searches kc;
// an item to add is written to it.
static CFMutableDictionaryRef tl_query(const char *service, const char *account, SecKeychainRef kc, int add) {
	CFMutableDictionaryRef q = CFDictionaryCreateMutable(kCFAllocatorDefault, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(q, kSecClass, kSecClassGenericPassword);
	CFStringRef s = tl_string(service);
	CFDictionarySetValue(q, kSecAttrService, s);
	CFRelease(s);
	CFStringRef a = tl_string(account);
	CFDictionarySetValue(q, kSecAttrAccount, a);
	CFRelease(a);
	if (kc != NULL) {
		if (add) {
			CFDictionarySetValue(q, kSecUseKeychain, kc);
		} else {
			CFArrayRef list = CFArrayCreate(kCFAllocatorDefault, (const void **)&kc, 1, &kCFTypeArrayCallBacks);
			CFDictionarySetValue(q, kSecMatchSearchList, list);
			CFRelease(list);
		}
	}
	return q;
}

static OSStatus tl_put(const char *service, const char *account, SecKeychainRef kc, const void *data, long n) {
	CFDataRef d = CFDataCreate(kCFAllocatorDefault, data, n);
	CFMutableDictionaryRef q = tl_query(service, account, kc, 0);
	CFMutableDictionaryRef change = CFDictionaryCreateMutable(kCFAllocatorDefault, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(change, kSecValueData, d);
	OSStatus st = SecItemUpdate(q, change);
	CFRelease(change);
	CFRelease(q);
	if (st == errSecItemNotFound) {
		CFMutableDictionaryRef add = tl_query(service, account, kc, 1);
		CFDictionarySetValue(add, kSecValueData, d);
		st = SecItemAdd(add, NULL);
		CFRelease(add);
	}
	CFRelease(d);
	return st;
}

// tl_get copies the item's data to a malloc'd buffer the caller frees.
static OSStatus tl_get(const char *service, const char *account, SecKeychainRef kc, void **out, long *n) {
	CFMutableDictionaryRef q = tl_query(service, account, kc, 0);
	CFDictionarySetValue(q, kSecReturnData, kCFBooleanTrue);
	CFDictionarySetValue(q, kSecMatchLimit, kSecMatchLimitOne);
	CFTypeRef r = NULL;
	OSStatus st = SecItemCopyMatching(q, &r);
	CFRelease(q);
	if (st != errSecSuccess) {
		return st;
	}
	if (r == NULL || CFGetTypeID(r) != CFDataGetTypeID()) {
		if (r != NULL) {
			CFRelease(r);
		}
		return errSecInternalError;
	}
	CFDataRef d = (CFDataRef)r;
	*n = CFDataGetLength(d);
	*out = malloc(*n > 0 ? *n : 1);
	if (*out == NULL) {
		CFRelease(d);
		return errSecAllocate;
	}
	memcpy(*out, CFDataGetBytePtr(d), *n);
	CFRelease(d);
	return errSecSuccess;
}

static OSStatus tl_delete(const char *service, const char *account, SecKeychainRef kc) {
	CFMutableDictionaryRef q = tl_query(service, account, kc, 0);
	OSStatus st = SecItemDelete(q);
	CFRelease(q);
	return st;
}

// SecKeychainCreate and SecKeychainDelete are deprecated since the macOS 12
// SDK. Only the keychain file of a test or an isolated store uses them; the
// secrets ADR (docs/adr/0003-secret-storage.md) records the move to the data
// protection keychain.
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
static OSStatus tl_create_keychain(const char *path, const char *password, SecKeychainRef *out) {
	return SecKeychainCreate(path, (UInt32)strlen(password), password, false, NULL, out);
}

static OSStatus tl_delete_keychain(SecKeychainRef kc) {
	return SecKeychainDelete(kc);
}
#pragma clang diagnostic pop
*/
import "C"

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"unsafe"
)

// Keychain is a [Store] in a macOS keychain: each value is a generic
// password item whose service is the store's service and whose account is
// the reference. It is safe for concurrent use.
type Keychain struct {
	service string
	mu      sync.Mutex
	// kc is the keychain file of [CreateKeychainFile]; nil is the user's
	// default keychain search list.
	kc C.SecKeychainRef
}

var _ Store = (*Keychain)(nil)

// OpenKeychain returns the store of service in the user's default
// keychain.
func OpenKeychain(service string) (*Keychain, error) {
	if service == "" {
		return nil, errors.New("secrets: a keychain store needs a service name")
	}
	return &Keychain{service: service}, nil
}

// CreateKeychainFile creates a new, unlocked keychain file at path, which
// must not exist, and returns the store of service in it and a function
// that deletes the file. The user's default keychain and search list stay
// as they are, so tests use it to touch no keychain of the user.
func CreateKeychainFile(path, service string) (*Keychain, func() error, error) {
	if service == "" {
		return nil, nil, errors.New("secrets: a keychain store needs a service name")
	}
	pass := make([]byte, 16)
	if _, err := rand.Read(pass); err != nil {
		return nil, nil, err
	}
	cpath, cpass := C.CString(path), C.CString(hex.EncodeToString(pass))
	defer C.free(unsafe.Pointer(cpath))
	defer C.free(unsafe.Pointer(cpass))
	var kc C.SecKeychainRef
	if st := C.tl_create_keychain(cpath, cpass, &kc); st != C.errSecSuccess {
		return nil, nil, statusError("create the keychain file", st)
	}
	k := &Keychain{service: service, kc: kc}
	var once sync.Once
	var closeErr error
	remove := func() error {
		once.Do(func() {
			k.mu.Lock()
			defer k.mu.Unlock()
			if st := C.tl_delete_keychain(k.kc); st != C.errSecSuccess {
				closeErr = statusError("delete the keychain file", st)
			}
			C.CFRelease(C.CFTypeRef(k.kc))
			var none C.SecKeychainRef
			k.kc = none
		})
		return closeErr
	}
	return k, remove, nil
}

// Put stores v under ref, replacing a value it holds.
func (k *Keychain) Put(ctx context.Context, ref Ref, v Value) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkPut(ref, v); err != nil {
		return err
	}
	service, account := C.CString(k.service), C.CString(string(ref))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	data := C.CBytes(v.b)
	defer C.free(data)
	k.mu.Lock()
	defer k.mu.Unlock()
	if st := C.tl_put(service, account, k.kc, data, C.long(len(v.b))); st != C.errSecSuccess {
		return statusError("store the value", st)
	}
	return nil
}

// Get returns the value under ref.
func (k *Keychain) Get(ctx context.Context, ref Ref) (Value, error) {
	if err := ctx.Err(); err != nil {
		return Value{}, err
	}
	if err := checkRef(ref); err != nil {
		return Value{}, err
	}
	service, account := C.CString(k.service), C.CString(string(ref))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	var out unsafe.Pointer
	var n C.long
	k.mu.Lock()
	st := C.tl_get(service, account, k.kc, &out, &n)
	k.mu.Unlock()
	if st != C.errSecSuccess {
		return Value{}, statusError("read the value", st)
	}
	defer C.free(out)
	return Value{b: C.GoBytes(out, C.int(n))}, nil
}

// Delete removes the value under ref.
func (k *Keychain) Delete(ctx context.Context, ref Ref) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkRef(ref); err != nil {
		return err
	}
	service, account := C.CString(k.service), C.CString(string(ref))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	k.mu.Lock()
	defer k.mu.Unlock()
	switch st := C.tl_delete(service, account, k.kc); st {
	case C.errSecSuccess, C.errSecItemNotFound:
		return nil
	default:
		return statusError("delete the value", st)
	}
}

// statusError maps a Security framework status to the store's errors. It
// names the operation and the status code, never a value.
func statusError(op string, st C.OSStatus) error {
	switch st {
	case C.errSecItemNotFound:
		return ErrNotFound
	case C.errSecInteractionNotAllowed, C.errSecAuthFailed, C.errSecUserCanceled, C.errSecNotAvailable,
		C.errSecNoSuchKeychain:
		return fmt.Errorf("%w: %s: status %s", ErrUnavailable, op, strconv.Itoa(int(st)))
	default:
		return fmt.Errorf("secrets: %s: keychain status %s", op, strconv.Itoa(int(st)))
	}
}
