//go:build darwin && cgo

package darwinkeychain

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security -framework LocalAuthentication
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

extern CFTypeRef hc_no_ui_context(void);

static CFStringRef hc_string(const char *value, size_t length) {
    return CFStringCreateWithBytes(kCFAllocatorDefault, (const UInt8 *)value, (CFIndex)length, kCFStringEncodingUTF8, false);
}

static CFMutableDictionaryRef hc_query(const char *account, size_t account_len, const char *service, size_t service_len, int return_data, int allow_ui) {
    CFStringRef account_ref = hc_string(account, account_len);
    CFStringRef service_ref = hc_string(service, service_len);
    if (account_ref == NULL || service_ref == NULL) {
        if (account_ref) CFRelease(account_ref);
        if (service_ref) CFRelease(service_ref);
        return NULL;
    }
    CFMutableDictionaryRef query = CFDictionaryCreateMutable(kCFAllocatorDefault, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    CFDictionarySetValue(query, kSecClass, kSecClassGenericPassword);
    CFDictionarySetValue(query, kSecAttrAccount, account_ref);
    CFDictionarySetValue(query, kSecAttrService, service_ref);
    CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitOne);
    if (!allow_ui) {
        CFTypeRef auth_context = hc_no_ui_context();
        if (auth_context == NULL) {
            CFRelease(query);
            CFRelease(account_ref);
            CFRelease(service_ref);
            return NULL;
        }
        CFDictionarySetValue(query, kSecUseAuthenticationContext, auth_context);
        CFRelease(auth_context);
    }
    if (return_data) {
        CFDictionarySetValue(query, kSecReturnData, kCFBooleanTrue);
    } else {
        CFDictionarySetValue(query, kSecReturnAttributes, kCFBooleanTrue);
    }
    CFRelease(account_ref);
    CFRelease(service_ref);
    return query;
}

static OSStatus hc_presence(const char *account, size_t account_len, const char *service, size_t service_len) {
    CFMutableDictionaryRef query = hc_query(account, account_len, service, service_len, 0, 0);
    if (query == NULL) return errSecParam;
    CFTypeRef result = NULL;
    OSStatus status = SecItemCopyMatching(query, &result);
    if (result) CFRelease(result);
    CFRelease(query);
    return status;
}

static OSStatus hc_set(const char *account, size_t account_len, const char *service, size_t service_len, const unsigned char *value, size_t value_len, int exists) {
    CFDataRef data = CFDataCreate(kCFAllocatorDefault, value, (CFIndex)value_len);
    if (data == NULL) return errSecAllocate;
    OSStatus status;
    if (exists) {
        CFMutableDictionaryRef query = hc_query(account, account_len, service, service_len, 0, 1);
        if (query == NULL) { CFRelease(data); return errSecParam; }
        CFDictionaryRemoveValue(query, kSecReturnAttributes);
        CFDictionaryRemoveValue(query, kSecMatchLimit);
        const void *keys[] = { kSecValueData };
        const void *values[] = { data };
        CFDictionaryRef attrs = CFDictionaryCreate(kCFAllocatorDefault, keys, values, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
        status = SecItemUpdate(query, attrs);
        CFRelease(attrs);
        CFRelease(query);
    } else {
        CFStringRef account_ref = hc_string(account, account_len);
        CFStringRef service_ref = hc_string(service, service_len);
        if (account_ref == NULL || service_ref == NULL) {
            if (account_ref) CFRelease(account_ref);
            if (service_ref) CFRelease(service_ref);
            CFRelease(data);
            return errSecParam;
        }
        const void *keys[] = { kSecClass, kSecAttrAccount, kSecAttrService, kSecValueData };
        const void *values[] = { kSecClassGenericPassword, account_ref, service_ref, data };
        CFDictionaryRef attrs = CFDictionaryCreate(kCFAllocatorDefault, keys, values, 4, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
        status = SecItemAdd(attrs, NULL);
        CFRelease(attrs);
        CFRelease(account_ref);
        CFRelease(service_ref);
    }
    CFRelease(data);
    return status;
}

static OSStatus hc_session(int *graphic, int *remote) {
    SecuritySessionId session_id = 0;
    SessionAttributeBits attributes = 0;
    OSStatus status = SessionGetInfo(callerSecuritySession, &session_id, &attributes);
    if (status == errSecSuccess) {
        *graphic = (attributes & sessionHasGraphicAccess) != 0;
        *remote = (attributes & sessionIsRemote) != 0;
    }
    return status;
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

func keychainPresence(account, service string) int {
	return int(C.hc_presence(cString(account), C.size_t(len(account)), cString(service), C.size_t(len(service))))
}

func keychainSet(account, service string, value []byte, exists bool) int {
	var valuePointer *C.uchar
	if len(value) != 0 {
		valuePointer = (*C.uchar)(unsafe.Pointer(&value[0]))
	}
	existing := C.int(0)
	if exists {
		existing = 1
	}
	return int(C.hc_set(cString(account), C.size_t(len(account)), cString(service), C.size_t(len(service)), valuePointer, C.size_t(len(value)), existing))
}

func securitySession() (bool, bool, error) {
	var graphic, remote C.int
	status := C.hc_session(&graphic, &remote)
	if status != 0 {
		return false, false, errors.New("caller security session could not be inspected")
	}
	return graphic != 0, remote != 0, nil
}

func cString(value string) *C.char {
	if len(value) == 0 {
		return nil
	}
	return (*C.char)(unsafe.Pointer(unsafe.StringData(value)))
}
