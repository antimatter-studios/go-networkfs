// Whether a failing stat or listdir keeps C memory the caller cannot free
// (#250).
//
// The message a failed call returns is the caller's to free. A second copy
// made on the way out is lost: the caller never sees it. One call loses a few
// dozen bytes, so this repeats the call, frees every message it is given and
// asks the allocator how much is still held.
//
// Go's own memory does not come from malloc, so the allocator's count holds
// only what crossed the boundary and what the C library keeps.

#ifndef NETWORKFS_LEAK_CHECK_H
#define NETWORKFS_LEAK_CHECK_H

#include <stddef.h>
#include <stdio.h>
#ifdef __APPLE__
#include <malloc/malloc.h>
#else
#include <malloc.h>
#endif

typedef int (*leak_call)(int, char *, char **);
typedef void (*leak_free)(char *);

#define LEAK_CALLS 2000
// The smallest block either allocator hands out is 16 bytes or more, so one
// lost string a call is at least twice this. What is under it is the few
// freed blocks each thread's cache keeps, which do not grow with the calls.
#define LEAK_BYTES_PER_CALL 8

// The bytes the C allocator has handed out and not been given back.
static size_t leak_allocated(void) {
#ifdef __APPLE__
    return mstats().bytes_used;
#else
    struct mallinfo2 info = mallinfo2();
    return info.uordblks + info.hblkhd;
#endif
}

// Makes calls failing calls. Returns how many returned 0, or differed from
// gives_message in whether they handed over a message.
static int leak_repeat(leak_call call, leak_free release, int gives_message, int id, const char *path, int calls) {
    int wrong = 0;
    for (int i = 0; i < calls; i++) {
        char *message = NULL;
        if (call(id, (char *)path, &message) == 0 || (message != NULL) != gives_message) wrong++;
        if (message) release(message);
    }
    return wrong;
}

// Returns 1 if LEAK_CALLS failing calls each gave a message, or none when
// gives_message is 0, and left the allocator holding no more than before.
static int leak_free_of(const char *name, leak_call call, leak_free release, int gives_message, int id,
                        const char *path) {
    int wrong = leak_repeat(call, release, gives_message, id, path, LEAK_CALLS / 10);
    size_t before = leak_allocated();
    wrong += leak_repeat(call, release, gives_message, id, path, LEAK_CALLS);
    size_t after = leak_allocated();
    int ok = wrong == 0 && after < before + (size_t)LEAK_CALLS * LEAK_BYTES_PER_CALL;
    if (!ok) {
        fprintf(stderr, "  %s: %d calls did not fail as expected; %zu bytes held before %d calls, %zu after\n",
                name, wrong, before, LEAK_CALLS, after);
    }
    return ok;
}

#endif
