// What a per-driver archive does when its server stops answering (#212).
//
// Built once for each archive, with -DDRIVER=<prefix> and
// -DDRIVER_HEADER="lib<prefix>.h", against an archive built with the
// cabifaults tag. The Go tests beside the wrappers cover every export; this
// covers what they cannot: <prefix>_set_deadline_ms is in the archive and its
// header, and a C caller that uses it gets 4 back instead of waiting.
//
// The WebDAV archive has no driver to swap, so -DHTTP_MOUNT mounts it on a
// server here that answers the mount and nothing else.

#include <arpa/inet.h>
#include <netinet/in.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <time.h>
#include <unistd.h>

#include DRIVER_HEADER

#define JOIN_(a, b) a##b
#define JOIN(a, b) JOIN_(a, b)
#define F(name) JOIN(DRIVER, name)
#define NAME_(a) #a
#define NAME(a) NAME_(a)

static int failures = 0;
static int checks = 0;

#define EXPECTED_CHECKS 4

static void check(int cond, const char *what) {
    checks++;
    if (!cond) {
        failures++;
        fprintf(stderr, "FAIL: %s: %s\n", NAME(DRIVER), what);
    }
}

#ifdef HTTP_MOUNT
// Answers OPTIONS, the mount's connection check, and keeps the connection of
// every other request open without a word.
static void *serve(void *arg) {
    static const char ok[] =
        "HTTP/1.1 200 OK\r\nDAV: 1\r\nContent-Length: 0\r\nConnection: close\r\n\r\n";
    int listener = *(int *)arg;
    for (;;) {
        int fd = accept(listener, NULL, NULL);
        if (fd < 0) return NULL;
        char request[4096];
        if (read(fd, request, sizeof request) < 8 || memcmp(request, "OPTIONS ", 8) != 0) continue;
        (void)!write(fd, ok, sizeof ok - 1);
        close(fd);
    }
}

static int start_server(void) {
    static int listener;
    struct sockaddr_in addr;
    socklen_t len = sizeof addr;
    memset(&addr, 0, sizeof addr);
    addr.sin_family = AF_INET;
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    listener = socket(AF_INET, SOCK_STREAM, 0);
    pthread_t thread;
    if (listener < 0 || bind(listener, (struct sockaddr *)&addr, sizeof addr) != 0 ||
        listen(listener, 16) != 0 || getsockname(listener, (struct sockaddr *)&addr, &len) != 0 ||
        pthread_create(&thread, NULL, serve, &listener) != 0) {
        perror("deadline.c: server");
        exit(1);
    }
    return ntohs(addr.sin_port);
}
#endif

int main(void) {
    // A call without a deadline would wait forever: end the run instead.
    alarm(60);

#ifdef HTTP_MOUNT
    char config[128];
    snprintf(config, sizeof config, "{\"url\":\"http://127.0.0.1:%d\"}", start_server());
    check(F(_mount)(1, config) == 0, "the mount succeeds");
#else
    F(_inject_faults)();
    check(F(_mount)(1, "{}") == 0, "the mount succeeds");
#endif

    F(_set_deadline_ms)(100);
    char *out = NULL;
    time_t start = time(NULL);
    check(F(_stat)(1, "/hung", &out) == 4, "a stat that is never answered returns 4");
    check(time(NULL) - start < 30, "and returns at its deadline");
    if (out) F(_free)(out);

    // The deadline is each call's own: the next one gets a whole one.
    out = NULL;
    check(F(_stat)(1, "/hung", &out) == 4, "so does the next");
    if (out) F(_free)(out);

    if (checks != EXPECTED_CHECKS) {
        fprintf(stderr, "FAIL: %s: %d checks ran, %d expected\n", NAME(DRIVER), checks, EXPECTED_CHECKS);
        failures++;
    }
    // Quiet on success: the suite's output is budgeted.
    if (failures != 0) printf("%s deadline: %d checks, %d failures\n", NAME(DRIVER), checks, failures);
    return failures == 0 ? 0 : 1;
}
