//go:build darwin && cgo && !crosscheck

package secrets

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#define __STDC_WANT_LIB_EXT1__ 1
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

// tl_put deletes every item with the service and account, then adds the
// new one. It never updates an item in place: over the default search
// list an update would write the value into whichever keychain holds a
// matching item, one another program placed there included. The add
// writes to kc, or to the default keychain.
static OSStatus tl_put(const char *service, const char *account, SecKeychainRef kc, const void *data, long n) {
	CFMutableDictionaryRef q = tl_query(service, account, kc, 0);
	OSStatus st = SecItemDelete(q);
	CFRelease(q);
	if (st != errSecSuccess && st != errSecItemNotFound) {
		return st;
	}
	CFDataRef d = CFDataCreate(kCFAllocatorDefault, data, n);
	CFMutableDictionaryRef add = tl_query(service, account, kc, 1);
	CFDictionarySetValue(add, kSecValueData, d);
	st = SecItemAdd(add, NULL);
	CFRelease(add);
	CFRelease(d);
	return st;
}

// tl_free_zeroed clears n bytes at p before it frees them, so a secret
// does not stay in freed memory.
static void tl_free_zeroed(void *p, long n) {
	if (p == NULL) {
		return;
	}
	if (n > 0) {
		memset_s(p, (rsize_t)n, 0, (rsize_t)n);
	}
	free(p);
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

// tl_list writes the accounts of every generic password item of the
// service in kc, or the default search list, to a malloc'd buffer the
// caller frees, each followed by a newline. A reference never holds one.
static OSStatus tl_list(const char *service, SecKeychainRef kc, char **out, long *n) {
	CFMutableDictionaryRef q = CFDictionaryCreateMutable(kCFAllocatorDefault, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(q, kSecClass, kSecClassGenericPassword);
	CFStringRef s = tl_string(service);
	CFDictionarySetValue(q, kSecAttrService, s);
	CFRelease(s);
	if (kc != NULL) {
		CFArrayRef list = CFArrayCreate(kCFAllocatorDefault, (const void **)&kc, 1, &kCFTypeArrayCallBacks);
		CFDictionarySetValue(q, kSecMatchSearchList, list);
		CFRelease(list);
	}
	CFDictionarySetValue(q, kSecReturnAttributes, kCFBooleanTrue);
	CFDictionarySetValue(q, kSecMatchLimit, kSecMatchLimitAll);
	CFTypeRef r = NULL;
	OSStatus st = SecItemCopyMatching(q, &r);
	CFRelease(q);
	*out = NULL;
	*n = 0;
	if (st == errSecItemNotFound) {
		return errSecSuccess;
	}
	if (st != errSecSuccess) {
		return st;
	}
	if (r == NULL || CFGetTypeID(r) != CFArrayGetTypeID()) {
		if (r != NULL) {
			CFRelease(r);
		}
		return errSecInternalError;
	}
	CFArrayRef items = (CFArrayRef)r;
	CFIndex count = CFArrayGetCount(items);
	// A reference is at most 128 bytes; one more for the newline.
	char *buf = malloc((size_t)(count > 0 ? count : 1) * 130);
	if (buf == NULL) {
		CFRelease(items);
		return errSecAllocate;
	}
	long used = 0;
	for (CFIndex i = 0; i < count; i++) {
		CFDictionaryRef item = CFArrayGetValueAtIndex(items, i);
		CFStringRef account = CFDictionaryGetValue(item, kSecAttrAccount);
		if (account == NULL || CFGetTypeID(account) != CFStringGetTypeID()) {
			continue;
		}
		if (CFStringGetCString(account, buf + used, 129, kCFStringEncodingUTF8)) {
			used += (long)strlen(buf + used);
			buf[used++] = '\n';
		}
	}
	CFRelease(items);
	*out = buf;
	*n = used;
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"unsafe"
)

// Keychain is a [Store] in a macOS keychain: each value is a generic
// password item whose service is the store's service and whose account is
// the reference. It is safe for concurrent use, and operations run
// concurrently.
//
// The Security framework calls take no context. A check before each call
// honors a canceled context, but a call that waits, for example on a
// keychain unlock prompt, holds its goroutine until the prompt ends; the
// caller bounds the wait it can afford around the store.
type Keychain struct {
	service string
	// mu guards kc against its removal: operations hold it for reading,
	// the removal of a keychain file for writing. A store of the default
	// keychain is never removed, so its operations never wait on it.
	mu sync.RWMutex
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
	b := v.Reveal()
	data := C.CBytes(b)
	n := C.long(len(b))
	clear(b)
	defer C.tl_free_zeroed(data, n)
	k.mu.RLock()
	defer k.mu.RUnlock()
	if st := C.tl_put(service, account, k.kc, data, n); st != C.errSecSuccess {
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
	k.mu.RLock()
	st := C.tl_get(service, account, k.kc, &out, &n)
	k.mu.RUnlock()
	if st != C.errSecSuccess {
		return Value{}, statusError("read the value", st)
	}
	defer C.tl_free_zeroed(out, n)
	b := C.GoBytes(out, C.int(n))
	v := NewValue(b)
	clear(b)
	return v, nil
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
	k.mu.RLock()
	defer k.mu.RUnlock()
	switch st := C.tl_delete(service, account, k.kc); st {
	case C.errSecSuccess, C.errSecItemNotFound:
		return nil
	default:
		return statusError("delete the value", st)
	}
}

// List returns the references of the store's service that begin with
// prefix, sorted. An account that is no valid reference is left out.
func (k *Keychain) List(ctx context.Context, prefix string) ([]Ref, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	service := C.CString(k.service)
	defer C.free(unsafe.Pointer(service))
	var out *C.char
	var n C.long
	k.mu.RLock()
	st := C.tl_list(service, k.kc, &out, &n)
	k.mu.RUnlock()
	if st != C.errSecSuccess {
		return nil, statusError("list the values", st)
	}
	if out == nil {
		return nil, nil
	}
	defer C.free(unsafe.Pointer(out))
	var refs []Ref
	for _, line := range strings.Split(C.GoStringN(out, C.int(n)), "\n") {
		if r := Ref(line); r.Valid() && strings.HasPrefix(line, prefix) {
			refs = append(refs, r)
		}
	}
	slices.Sort(refs)
	return slices.Compact(refs), nil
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
