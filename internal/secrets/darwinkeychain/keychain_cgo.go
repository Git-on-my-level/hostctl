//go:build darwin && cgo

package darwinkeychain

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security -framework LocalAuthentication
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>

extern CFTypeRef hc_no_ui_context(void);

static CFStringRef hc_string(const char *value, size_t length) {
    return CFStringCreateWithBytes(kCFAllocatorDefault, (const UInt8 *)value, (CFIndex)length, kCFStringEncodingUTF8, false);
}

static CFMutableDictionaryRef hc_query(SecKeychainRef keychain, const char *account, size_t account_len, const char *service, size_t service_len, int return_data, int allow_ui) {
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
    if (keychain != NULL) {
        const void *keychains[] = { keychain };
        CFArrayRef search_list = CFArrayCreate(kCFAllocatorDefault, keychains, 1, &kCFTypeArrayCallBacks);
        if (search_list == NULL) {
            CFRelease(query);
            CFRelease(account_ref);
            CFRelease(service_ref);
            return NULL;
        }
        CFDictionarySetValue(query, kSecMatchSearchList, search_list);
        CFRelease(search_list);
    }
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

static OSStatus hc_presence(SecKeychainRef keychain, const char *account, size_t account_len, const char *service, size_t service_len) {
    CFMutableDictionaryRef query = hc_query(keychain, account, account_len, service, service_len, 0, 0);
    if (query == NULL) return errSecParam;
    CFTypeRef result = NULL;
    OSStatus status = SecItemCopyMatching(query, &result);
    if (result) CFRelease(result);
    CFRelease(query);
    return status;
}

// hc_allow_same_user_access encodes the class's declared
// any_same_user_process assurance on the item's live access object. Passing a
// freshly constructed SecAccessRef while creating an item does not reliably
// persist the changed decrypt ACL on current macOS. The platform's own client
// therefore modifies the item's copied access object and installs it back; do
// the same here. SecKeychainItemSetAccess is deliberately allowed to display
// the platform authorization UI because secret_set is attended.
static OSStatus hc_allow_same_user_access(SecAccessRef access, int *changed) {
    if (access == NULL) return errSecParam;
    *changed = 0;
    CFArrayRef acls = NULL;
    OSStatus status = SecAccessCopySelectedACLList(access, CSSM_ACL_AUTHORIZATION_DECRYPT, &acls);
    if (status != errSecSuccess || acls == NULL || CFArrayGetCount(acls) < 1) {
        if (acls) CFRelease(acls);
        return status == errSecSuccess ? errSecParam : status;
    }
    SecACLRef acl = (SecACLRef)CFArrayGetValueAtIndex(acls, 0);
    CFArrayRef applications = NULL;
    CFStringRef prompt_description = NULL;
    CSSM_ACL_KEYCHAIN_PROMPT_SELECTOR prompt_selector;
    status = SecACLCopySimpleContents(acl, &applications, &prompt_description, &prompt_selector);
    if (status == errSecSuccess &&
        (applications != NULL ||
         (prompt_selector.flags & CSSM_ACL_KEYCHAIN_PROMPT_REQUIRE_PASSPHRASE) != 0)) {
        prompt_selector.flags &= ~CSSM_ACL_KEYCHAIN_PROMPT_REQUIRE_PASSPHRASE;
        status = SecACLSetSimpleContents(acl, NULL, prompt_description, &prompt_selector);
        if (status == errSecSuccess) *changed = 1;
    }
    if (applications) CFRelease(applications);
    if (prompt_description) CFRelease(prompt_description);
    CFRelease(acls);
    return status;
}

static OSStatus hc_prepare_same_user_access(SecKeychainItemRef item) {
    if (item == NULL) return errSecParam;
    SecAccessRef access = NULL;
    OSStatus status = SecKeychainItemCopyAccess(item, &access);
    int changed = 0;
    if (status == errSecSuccess) status = hc_allow_same_user_access(access, &changed);
    if (status == errSecSuccess && changed) status = SecKeychainItemSetAccess(item, access);
    if (access) CFRelease(access);
    return status;
}

// Build the same allow-any-application decrypt ACL that Apple's `security
// add-generic-password -A` passes at item creation. Starting with an empty
// trusted-application list is significant: SecAccessCreate(NULL) defaults to
// trusting the creating executable, while an empty list followed by a nil
// decrypt application list represents the explicit -A policy.
static OSStatus hc_create_same_user_access(const char *service, size_t service_len, SecAccessRef *access) {
    *access = NULL;
    CFStringRef description = hc_string(service, service_len);
    if (description == NULL) return errSecAllocate;
    CFArrayRef empty_apps = CFArrayCreate(kCFAllocatorDefault, NULL, 0, &kCFTypeArrayCallBacks);
    if (empty_apps == NULL) {
        CFRelease(description);
        return errSecAllocate;
    }
    OSStatus status = SecAccessCreate(description, empty_apps, access);
    int changed = 0;
    if (status == errSecSuccess) status = hc_allow_same_user_access(*access, &changed);
    if (status != errSecSuccess && *access != NULL) {
        CFRelease(*access);
        *access = NULL;
    }
    CFRelease(empty_apps);
    CFRelease(description);
    return status;
}

static OSStatus hc_copy_item(SecKeychainRef keychain, const char *account, size_t account_len, const char *service, size_t service_len, SecKeychainItemRef *item) {
    *item = NULL;
    CFMutableDictionaryRef query = hc_query(keychain, account, account_len, service, service_len, 0, 1);
    if (query == NULL) return errSecParam;
    CFDictionaryRemoveValue(query, kSecReturnAttributes);
    CFDictionarySetValue(query, kSecReturnRef, kCFBooleanTrue);
    CFTypeRef result = NULL;
    OSStatus status = SecItemCopyMatching(query, &result);
    CFRelease(query);
    if (status == errSecSuccess && result != NULL) {
        *item = (SecKeychainItemRef)result;
    } else if (result != NULL) {
        CFRelease(result);
    }
    return status;
}

static OSStatus hc_set(SecKeychainRef keychain, const char *account, size_t account_len, const char *service, size_t service_len, const unsigned char *value, size_t value_len, int exists) {
    CFDataRef data = CFDataCreate(kCFAllocatorDefault, value, (CFIndex)value_len);
    if (data == NULL) return errSecAllocate;
    OSStatus status;
    if (exists) {
        SecKeychainItemRef item = NULL;
        status = hc_copy_item(keychain, account, account_len, service, service_len, &item);
        if (status == errSecSuccess) status = hc_prepare_same_user_access(item);
        if (status == errSecSuccess) {
            CFMutableDictionaryRef query = hc_query(keychain, account, account_len, service, service_len, 0, 1);
            if (query == NULL) {
                status = errSecParam;
            } else {
                CFDictionaryRemoveValue(query, kSecReturnAttributes);
                CFDictionaryRemoveValue(query, kSecMatchLimit);
                const void *keys[] = { kSecValueData };
                const void *values[] = { data };
                CFDictionaryRef attrs = CFDictionaryCreate(kCFAllocatorDefault, keys, values, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
                status = SecItemUpdate(query, attrs);
                CFRelease(attrs);
                CFRelease(query);
            }
        }
        if (item) CFRelease(item);
    } else {
        SecKeychainAttribute attrs[] = {
            { kSecLabelItemAttr, (UInt32)service_len, (void *)service },
            { kSecServiceItemAttr, (UInt32)service_len, (void *)service },
            { kSecAccountItemAttr, (UInt32)account_len, (void *)account }
        };
        SecKeychainAttributeList attributes = { 3, attrs };
        SecKeychainItemRef item = NULL;
        SecAccessRef access = NULL;
        status = hc_create_same_user_access(service, service_len, &access);
        if (status == errSecSuccess) {
            status = SecKeychainItemCreateFromContent(kSecGenericPasswordItemClass, &attributes, (UInt32)value_len, value, keychain, access, &item);
        }
        if (status == errSecSuccess && item != NULL) {
            status = hc_prepare_same_user_access(item);
            if (status != errSecSuccess) {
                // Best-effort rollback of the exact item created by this call.
                // Preserve the authorization failure as the public result; a
                // subsequent presence check will still report any rollback
                // failure as present rather than manufacturing success.
                SecKeychainItemDelete(item);
            }
        }
        if (access) CFRelease(access);
        if (item) CFRelease(item);
    }
    CFRelease(data);
    return status;
}

static OSStatus hc_create_keychain(const char *path, size_t path_len, const unsigned char *password, size_t password_len, SecKeychainRef *keychain) {
    char *terminated = calloc(path_len + 1, 1);
    if (terminated == NULL) return errSecAllocate;
    memcpy(terminated, path, path_len);
    OSStatus status = SecKeychainCreate(terminated, (UInt32)password_len, password, false, NULL, keychain);
    free(terminated);
    return status;
}

static OSStatus hc_unlock_keychain(SecKeychainRef keychain, const unsigned char *password, size_t password_len) {
    if (keychain == NULL) return errSecParam;
    return SecKeychainUnlock(keychain, (UInt32)password_len, password, true);
}

static OSStatus hc_open_keychain(const char *path, size_t path_len, SecKeychainRef *keychain) {
    char *terminated = calloc(path_len + 1, 1);
    if (terminated == NULL) return errSecAllocate;
    memcpy(terminated, path, path_len);
    OSStatus status = SecKeychainOpen(terminated, keychain);
    free(terminated);
    return status;
}

static OSStatus hc_delete_keychain(SecKeychainRef keychain) {
    if (keychain == NULL) return errSecParam;
    return SecKeychainDelete(keychain);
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

type keychainHandle struct {
	reference C.SecKeychainRef
}

// NativeAvailable reports the compiled Security.framework implementation.
const NativeAvailable = true

func keychainPresence(account, service string) int {
	return keychainPresenceAt(nil, account, service)
}

func keychainSet(account, service string, value []byte, exists bool) int {
	return keychainSetAt(nil, account, service, value, exists)
}

func keychainPresenceAt(handle *keychainHandle, account, service string) int {
	var reference C.SecKeychainRef
	if handle != nil {
		reference = handle.reference
	}
	return int(C.hc_presence(reference, cString(account), C.size_t(len(account)), cString(service), C.size_t(len(service))))
}

func keychainSetAt(handle *keychainHandle, account, service string, value []byte, exists bool) int {
	var reference C.SecKeychainRef
	if handle != nil {
		reference = handle.reference
	}
	var valuePointer *C.uchar
	if len(value) != 0 {
		valuePointer = (*C.uchar)(unsafe.Pointer(&value[0]))
	}
	existing := C.int(0)
	if exists {
		existing = 1
	}
	return int(C.hc_set(reference, cString(account), C.size_t(len(account)), cString(service), C.size_t(len(service)), valuePointer, C.size_t(len(value)), existing))
}

func keychainCreate(path string, password []byte) (*keychainHandle, int) {
	var passwordPointer *C.uchar
	if len(password) != 0 {
		passwordPointer = (*C.uchar)(unsafe.Pointer(&password[0]))
	}
	var reference C.SecKeychainRef
	status := C.hc_create_keychain(cString(path), C.size_t(len(path)), passwordPointer, C.size_t(len(password)), &reference)
	if status != 0 || reference == 0 {
		return nil, int(status)
	}
	return &keychainHandle{reference: reference}, int(status)
}

func keychainUnlock(handle *keychainHandle, password []byte) int {
	if handle == nil {
		return int(C.errSecParam)
	}
	var passwordPointer *C.uchar
	if len(password) != 0 {
		passwordPointer = (*C.uchar)(unsafe.Pointer(&password[0]))
	}
	return int(C.hc_unlock_keychain(handle.reference, passwordPointer, C.size_t(len(password))))
}

func keychainOpen(path string) (*keychainHandle, int) {
	var reference C.SecKeychainRef
	status := C.hc_open_keychain(cString(path), C.size_t(len(path)), &reference)
	if status != 0 || reference == 0 {
		return nil, int(status)
	}
	return &keychainHandle{reference: reference}, int(status)
}

func keychainDelete(handle *keychainHandle) int {
	if handle == nil {
		return int(C.errSecParam)
	}
	return int(C.hc_delete_keychain(handle.reference))
}

func keychainRelease(handle *keychainHandle) {
	if handle != nil && handle.reference != 0 {
		C.CFRelease(C.CFTypeRef(handle.reference))
		handle.reference = 0
	}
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
