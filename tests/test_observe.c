// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
#include "observe.h"
#include "util.h"
#include <assert.h>
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <unistd.h>

static uint64_t u64(const uint8_t *p) {uint64_t v=0;for(unsigned i=0;i<8;i++)v|=(uint64_t)p[i]<<(8*i);return v;}
int main(void) {
    char dir[]="/tmp/cstl-obs-XXXXXX";assert(mkdtemp(dir));
    char path[108];assert(snprintf(path,sizeof path,"%s/observe.sock",dir)>0);
    struct sockaddr_un addr={.sun_family=AF_UNIX};strcpy(addr.sun_path,path);
    int fd=socket(AF_UNIX,SOCK_DGRAM|SOCK_NONBLOCK,0);assert(fd>=0);
    assert(!bind(fd,(struct sockaddr*)&addr,sizeof addr));assert(!chmod(path,0600));
    uint8_t node[32]={1},proof[32]={2},raw[OBS_SIZE];
    assert(!setenv("CONSTELLA_OBSERVE_SOCKET",path,1));observe_start(node);
    assert(observe_enabled());assert(recv(fd,raw,sizeof raw,0)==OBS_SIZE);
    assert(!memcmp(raw,"CSTLOBS1",8) && raw[88]==OBS_SELF && !memcmp(raw+104,node,32));
    observe_event(OBS_ACCEPTED,0,NULL,proof,7,0,4,OBS_RTT_UNKNOWN);
    assert(recv(fd,raw,sizeof raw,0)==OBS_SIZE && raw[88]==OBS_ACCEPTED && raw[92]==7);
    assert(!memcmp(raw+168,proof,32));
    uint64_t start=now_ns();
    for(int i=0;i<10000;i++)observe_event(OBS_ACCEPTED,0,NULL,proof,7,0,4,OBS_RTT_UNKNOWN);
    assert(now_ns()-start<1000000000ULL); /* A full receiver never waits. */
    while(recv(fd,raw,sizeof raw,0)>0){}
    usleep(1100000);
    observe_event(OBS_STATUS,0,NULL,proof,7,0,0,OBS_RTT_UNKNOWN);
    assert(recv(fd,raw,sizeof raw,0)==OBS_SIZE && u64(raw+200)>0);
    observe_stop();
    assert(!chmod(dir,0755));observe_start(node);
    observe_event(OBS_ACCEPTED,0,NULL,proof,7,0,4,OBS_RTT_UNKNOWN);
    assert(recv(fd,raw,sizeof raw,0)<0 && (errno==EAGAIN || errno==EWOULDBLOCK));
    observe_stop();assert(!chmod(dir,0700));
    assert(!unlink(path));assert(!symlink("missing",path));observe_start(node);
    observe_event(OBS_ACCEPTED,0,NULL,proof,7,0,4,OBS_RTT_UNKNOWN);
    assert(recv(fd,raw,sizeof raw,0)<0);
    observe_stop();close(fd);assert(!unlink(path));assert(!rmdir(dir));
    unsetenv("CONSTELLA_OBSERVE_SOCKET");observe_start(node);assert(!observe_enabled());
    puts("observe: wire, private paths, full socket and rate limits PASS");return 0;
}
