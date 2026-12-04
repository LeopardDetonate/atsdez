// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
/* Exercise completion and observation overflow independently of TCP timing. */
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <errno.h>
#include <assert.h>
#include "chain.h"
static int writes, allow_write;
static ssize_t observed_send(int fd, const void *p, size_t n, int flags);
#define send observed_send
#include "../src/net.c"
#undef send

static ssize_t observed_send(int fd,const void *p,size_t n,int flags) {
    (void)fd;(void)p;(void)flags;
    if(allow_write) return (ssize_t)n;
    if(writes++==0) return (ssize_t)(n/2);
    errno=EAGAIN;return -1;
}
int main(void) {
    char dir[]="/tmp/cstl-obs-net-XXXXXX";assert(mkdtemp(dir));
    struct sockaddr_un address={.sun_family=AF_UNIX};
    assert(snprintf(address.sun_path,sizeof address.sun_path,"%s/o.sock",dir)>0);
    int observer=socket(AF_UNIX,SOCK_DGRAM|SOCK_NONBLOCK,0);assert(observer>=0);
    assert(!bind(observer,(struct sockaddr*)&address,sizeof address));assert(!chmod(address.sun_path,0600));
    assert(!setenv("CONSTELLA_OBSERVE_SOCKET",address.sun_path,1));
    uint8_t local[32]={1},data[OBS_SIZE];observe_start(local);
    assert(recv(observer,data,sizeof data,0)==OBS_SIZE && data[88]==OBS_SELF);
    int pair[2];assert(!socketpair(AF_UNIX,SOCK_STREAM,0,pair));
    peer_t *p=&P[0];memset(p,0,sizeof *p);p->fd=pair[0];p->state=P_UP;p->auth_ready=1;p->hello=1;p->born=7;p->peer_id[0]=2;
    share_t s={0};s.version=SHARE_VERSION;s.bits=GENESIS_BITS;s.time=(uint64_t)now_sec();s.height=1;
    uint8_t raw[SHARE_MSG_MAX];size_t n=share_msg(raw,sizeof raw,&s,NULL,0,NULL,0);
    net_send(0,MSG_SHARE,raw,(uint16_t)n);
    assert(p->obs_count==1);
    assert(recv(observer,data,sizeof data,0)==OBS_SIZE && data[88]==OBS_QUEUED);
    flush(0);
    assert(p->txn>0 && p->obs_count==1);
    assert(recv(observer,data,sizeof data,0)<0); /* Half a frame is not written. */
    allow_write=1;flush(0);
    assert(p->txn==0 && p->obs_count==0);
    assert(recv(observer,data,sizeof data,0)==OBS_SIZE && data[88]==OBS_WRITTEN);
    for(int i=0;i<40;i++){s.k=(uint64_t)i;n=share_msg(raw,sizeof raw,&s,NULL,0,NULL,0);net_send(0,MSG_SHARE,raw,(uint16_t)n);}
    assert(p->obs_count==32 && p->txn>0); /* No observation cap discards output. */
    while(recv(observer,data,sizeof data,0)>0)assert(data[88]!=OBS_WRITTEN);
    drop(0);
    while(recv(observer,data,sizeof data,0)>0)assert(data[88]!=OBS_WRITTEN);
    close(pair[1]);observe_stop();close(observer);unlink(address.sun_path);rmdir(dir);
    puts("observe network: partial/full write, marker overflow and disconnect PASS");return 0;
}
