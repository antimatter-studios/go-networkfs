// What a per-driver archive reports when a transfer fails (#142).
//
// Built once for each archive, with -DDRIVER=<prefix> and
// -DDRIVER_HEADER="lib<prefix>.h", against an archive built with the
// cabifaults tag, whose <prefix>_inject_faults swaps the driver for one that
// fails by the path asked for (internal/cabifault). No server is involved:
// what is tested is the export between the driver and the caller.
//
// A download is all of the file or a failure, never a successful prefix, and
// an upload the driver did not accept is never a success. A failed stat or
// listdir hands over its message and keeps no copy of it (#250).

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include DRIVER_HEADER
#include "leak_check.h"

#define JOIN_(a, b) a##b
#define JOIN(a, b) JOIN_(a, b)
#define F(name) JOIN(DRIVER, name)
#define NAME_(a) #a
#define NAME(a) NAME_(a)

static int failures = 0;
static int checks = 0;

#define EXPECTED_CHECKS 17

static void check(int cond, const char *what) {
    checks++;
    if (!cond) {
        failures++;
        fprintf(stderr, "FAIL: %s: %s\n", NAME(DRIVER), what);
    }
}

// A download of path fails and leaves nothing to free.
static void download_fails(const char *path, const char *what) {
    static char sentinel;
    ByteSlice out;
    out.data = &sentinel;
    out.len = 7;
    int rc = F(_openfile)(1, (char *)path, &out);
    check(rc != 0 && out.data == NULL && out.len == 0, what);
    if (out.data && out.data != &sentinel) F(_free)(out.data);
}

static void upload_returns(const char *path, ByteSlice data, int succeeds, const char *what) {
    check((F(_writefile)(1, (char *)path, data) == 0) == succeeds, what);
}

int main(void) {
    F(_inject_faults)();
    check(F(_mount)(1, "{}") == 0, "mounting the fault driver succeeds");

    ByteSlice out;
    out.data = NULL;
    out.len = 0;
    check(F(_openfile)(1, "/whole", &out) == 0 && out.len == 10 && out.data != NULL &&
              memcmp(out.data, "0123456789", 10) == 0,
          "a whole download succeeds");
    if (out.data) F(_free)(out.data);
    out.data = NULL;
    out.len = 7;
    check(F(_openfile)(1, "/empty", &out) == 0 && out.data == NULL && out.len == 0,
          "an empty download succeeds with no buffer");

    download_fails("/cut-short", "a download cut short of its length fails");
    download_fails("/broken", "a download that loses its connection fails");
    download_fails("/bad-close", "a download whose reader fails to close fails");
    download_fails("/missing", "a download that cannot be opened fails");

    ByteSlice data;
    data.data = "payload";
    data.len = 7;
    upload_returns("/whole", data, 1, "an accepted upload succeeds");
    upload_returns("/bad-write", data, 0, "an upload whose write fails fails");
    upload_returns("/short-write", data, 0, "an upload written in part fails");
    upload_returns("/bad-close", data, 0, "an upload rejected at close fails");
    upload_returns("/missing", data, 0, "an upload that cannot be created fails");

    // A buffer whose length cannot be represented, or that has a length and no
    // pointer, is refused before it is read or sent.
    int sent = (int)F(_fault_writes)();
    ByteSlice wrapped;
    wrapped.data = "payload";
    wrapped.len = ((size_t)1 << 32) + 7;
    upload_returns("/whole", wrapped, 0, "a write longer than 2^31 - 1 bytes fails");
    ByteSlice dangling;
    dangling.data = NULL;
    dangling.len = 7;
    upload_returns("/whole", dangling, 0, "a write with a length and no pointer fails");
    check((int)F(_fault_writes)() == sent, "a refused write sends nothing");

    check(leak_free_of("stat", F(_stat), F(_free), 1, 1, "/missing"), "a failed stat keeps no copy of its message");
    check(leak_free_of("listdir", F(_listdir), F(_free), 1, 1, "/missing"),
          "a failed listdir keeps no copy of its message");

    if (checks != EXPECTED_CHECKS) {
        fprintf(stderr, "FAIL: %s: %d checks ran, %d expected\n", NAME(DRIVER), checks, EXPECTED_CHECKS);
        failures++;
    }
    // Quiet on success: the suite's output is budgeted.
    if (failures != 0) printf("%s faults: %d checks, %d failures\n", NAME(DRIVER), checks, failures);
    return failures == 0 ? 0 : 1;
}
