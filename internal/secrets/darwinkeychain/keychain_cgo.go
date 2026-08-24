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

static OSStatus hc_copy_item(const char *account, size_t account_len, const char *service, size_t service_len, SecKeychainItemRef *item) {
    *item = NULL;
    CFMutableDictionaryRef query = hc_query(account, account_len, service, service_len, 0, 1);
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

static OSStatus hc_set(const char *account, size_t account_len, const char *service, size_t service_len, const unsigned char *value, size_t value_len, int exists) {
    CFDataRef data = CFDataCreate(kCFAllocatorDefault, value, (CFIndex)value_len);
    if (data == NULL) return errSecAllocate;
    OSStatus status;
    if (exists) {
        SecKeychainItemRef item = NULL;
        status = hc_copy_item(account, account_len, service, service_len, &item);
        if (status == errSecSuccess) status = hc_prepare_same_user_access(item);
        if (status == errSecSuccess) {
            CFMutableDictionaryRef query = hc_query(account, account_len, service, service_len, 0, 1);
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
        status = SecKeychainItemCreateFromContent(kSecGenericPasswordItemClass, &attributes, (UInt32)value_len, value, NULL, NULL, &item);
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
        if (item) CFRelease(item);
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
