// Sample one process at the benchmark boundaries. Build with clang on macOS.
#include <errno.h>
#include <inttypes.h>
#include <libproc.h>
#include <limits.h>
#include <mach/mach_time.h>
#include <stdio.h>
#include <stdlib.h>

int main(int argc, char **argv) {
    char *end;
    if (argc != 2)
        return 2;
    long pid = strtol(argv[1], &end, 10);
    if (errno || *end || pid <= 0 || pid > INT_MAX)
        return 2;

    struct rusage_info_v4 usage;
    if (proc_pid_rusage((int)pid, RUSAGE_INFO_V4, (rusage_info_t *)&usage)) {
        perror("proc_pid_rusage");
        return 1;
    }
    mach_timebase_info_data_t clock;
    if (mach_timebase_info(&clock) != KERN_SUCCESS)
        return 1;
    __uint128_t ticks = (__uint128_t)usage.ri_user_time + usage.ri_system_time;
    uint64_t cpu_ns = (uint64_t)(ticks * clock.numer / clock.denom);
    printf("{\"disk_bytes\":%" PRIu64 ",\"cpu_ns\":%" PRIu64
           ",\"peak_bytes\":%" PRIu64 "}\n",
           usage.ri_diskio_byteswritten, cpu_ns, usage.ri_lifetime_max_phys_footprint);
    return 0;
}
