//go:build cgo && !purego

package parser

/*
#include <stddef.h>
extern void ts_set_allocator(
	void *(*new_malloc)(size_t),
	void *(*new_calloc)(size_t, size_t),
	void *(*new_realloc)(void *, size_t),
	void (*new_free)(void *)
);
static void toolkit_use_native_ts_allocator(void) {
	ts_set_allocator(NULL, NULL, NULL, NULL);
}
*/
import "C"

// useNativeAllocator resets Tree-sitter's C allocator from go-tree-sitter's
// Go-callback wrapper back to direct libc malloc/calloc/realloc/free.
func useNativeAllocator() { C.toolkit_use_native_ts_allocator() }
