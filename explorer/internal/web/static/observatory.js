// free signals: https://194-242-56-10.sslip.io/m/gh
(() => {
  'use strict';
  const root = document.querySelector('.observatory');
  if (!root) return;
  const el = id => document.getElementById(`obs-${id}`);
  const canvas = el('canvas'), ctx = canvas.getContext('2d');
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  let state, stream, sources = [], rings = [], angle = 0, tilt = -.2;
  let paused = reduced.matches, dragging = false, lastX = 0, lastY = 0, lastFrame = 0;
  let receivedAt = 0, streamConnected = false, raf = 0;
  let peerMode = false, peerLinks = [], flows = [], seenTraces = new Set();
  let viewChoice=null;
  const originalText=Object.fromEntries(['height-label','sources-label','proofs-label','claims-label','caption','source-title','source-kind','reading','activity-title'].map(id=>[id,el(id).textContent]));
  const originalLegend=el('legend').innerHTML,originalCanvasLabel=canvas.getAttribute('aria-label');
  const fmt = n => Number(n).toLocaleString();
  const short = s => `${s.slice(0, 8)}…${s.slice(-4)}`;
  function hash(text) { let h = 2166136261; for (const c of text) h = Math.imul(h ^ c.charCodeAt(0), 16777619); return h >>> 0; }
  function position(id) {
    const z = (hash(id) / 4294967295) * 1.6 - .8;
    const a = hash(`longitude:${id}`) / 4294967295 * Math.PI * 2;
    const r = Math.sqrt(1 - z*z);
    return [r*Math.cos(a), z, r*Math.sin(a)];
  }
  function text(node, value) { node.textContent = value; }
  function peerPairs(links) {
    const pairs=new Map();
    for(const edge of links){const key=[edge.observer,edge.peer].sort().join(':');const old=pairs.get(key);if(!old || (!old.active && edge.active))pairs.set(key,edge);}
    return [...pairs.values()];
  }
  function updateStatus() {
    if (!state) return;
    if (peerMode) {
      const telemetry=state.telemetry, age=(Date.now()-Date.parse(telemetry.receiver_at))/1000;
      const live=telemetry.nodes.filter(n=>n.observer && (Date.now()-Date.parse(n.seen_at))<15000);
      const links=peerPairs(telemetry.links.filter(l=>l.active && (Date.now()-Date.parse(l.seen_at))<15000));
      const stale=!streamConnected || Date.now()-receivedAt>25000 || (telemetry.nodes.length>0 && age>15);
      root.dataset.state=stale?'stale':live.length?'live':'waiting';
      text(el('status'),stale?'Node telemetry stale · connections unknown':!telemetry.nodes.length?'Waiting for local C node telemetry':links.length?`${links.length} authenticated peer pair${links.length===1?'':'s'}`:'Local node · waiting for authenticated peers');
      text(el('mode'),telemetry.loss?'PEER VIEW · TELEMETRY LOSS':'AUTHENTICATED PEER VIEW');
      text(el('freshness'),telemetry.nodes.length?`Local telemetry ${Math.max(0,Math.floor(age))}s ago. ${telemetry.loss?'Some observations were dropped. ':''}${telemetry.truncated?'View truncated at configured limits. ':''}Remote acceptance and complete network coverage are unknown.`:'Start an instrumented node with this observer socket.');
      requestDraw();
      return;
    }
    const age = state.indexer_at.startsWith('0001-') ? Infinity : (Date.now() - Date.parse(state.indexer_at)) / 1000;
    const stale = !streamConnected || Date.now() - receivedAt > 25000 || age > 30;
    const replay = state.mode.startsWith('replay');
    root.dataset.state = stale ? 'stale' : replay ? 'replay' : state.connected && state.ready && state.mode === 'live' ? 'live' : 'waiting';
    text(el('status'), stale ? 'Observer stale · reconnecting' : !state.ready ? 'Committed view unavailable' : replay ? state.mode === 'replay-complete' ? 'Historical playback complete' : 'Historical proof playback' : !state.connected ? 'Observer running · peer disconnected' : state.mode !== 'live' ? 'Synchronizing verified history' : 'Observing committed proofs');
    text(el('mode'), replay ? state.mode === 'replay-complete' ? 'PLAYBACK COMPLETE' : 'HISTORICAL PLAYBACK' : state.mode === 'live' ? 'COMMITTED PROOF WINDOW' : 'SYNCHRONIZING');
    text(el('freshness'), Number.isFinite(age) ? `Observer heartbeat ${Math.max(0, Math.floor(age))}s ago. ${state.proofs.length} of at most ${state.window} recent proofs shown.` : 'Waiting for an observer heartbeat.');
  }
  function render(s, event) {
    if (state) {
      const [boot, seq] = s.cursor.split(':'), [oldBoot, oldSeq] = state.cursor.split(':');
      if (boot === oldBoot && BigInt(seq) < BigInt(oldSeq)) return;
    }
    state = s; receivedAt = Date.now();
    peerMode=Boolean(s.telemetry?.enabled) && viewChoice!=='discoveries';
    el('peers').hidden=el('discoveries').hidden=!s.telemetry?.enabled;
    el('discoveries').disabled=!s.ready;el('discoveries').title=s.ready?'':'No canonical proof window available';
    el('peers').setAttribute('aria-pressed',String(peerMode));el('discoveries').setAttribute('aria-pressed',String(!peerMode));
    if(!peerMode){for(const [id,value] of Object.entries(originalText))text(el(id),value);el('legend').innerHTML=originalLegend;canvas.setAttribute('aria-label',originalCanvasLabel);peerLinks=[];flows=[];}
    const proofs = s.proofs || [];
    const grouped = new Map();
    for (const p of proofs) {
      if (!grouped.has(p.miner)) grouped.set(p.miner, {id:p.miner, count:0, claims:0, blocks:0, pos:position(p.miner)});
      const source = grouped.get(p.miner); source.count++; source.claims += p.claims; source.blocks += p.block ? 1 : 0;
    }
    sources = [...grouped.values()].sort((a,b) => b.count-a.count || a.id.localeCompare(b.id));
    text(el('height'), s.ready ? fmt(s.height) : '—'); text(el('sources'), s.ready ? fmt(sources.length) : '—');
    text(el('proofs'), s.ready ? fmt(proofs.length) : '—'); text(el('claims'), s.ready ? fmt(proofs.reduce((n,p) => n+p.claims, 0)) : '—');
    text(el('chain'), s.chain);
    el('empty').hidden = s.ready && proofs.length > 0;
    text(el('empty'), s.ready ? 'No discoveries in the current window yet.' : 'Committed proof view unavailable. Retained lights are historical.');
    const list = el('source-list'); list.replaceChildren();
    for (const source of sources) {
      const li = document.createElement('li'), code = document.createElement('code'), small = document.createElement('small');
      text(code, short(source.id)); code.title = source.id;
      text(small, `${fmt(source.count)} proofs · ${fmt(source.blocks)} reward blocks · ${fmt(source.claims)} gap claims`);
      li.append(code, small); list.append(li);
    }
    if (!sources.length) { const li=document.createElement('li'); li.className='obs-note'; text(li,'No discovery sources in this window.'); list.append(li); }
    const journal = el('journal'); journal.replaceChildren();
    for (const p of proofs.slice(0, 18)) {
      const li = document.createElement('li'), title = document.createElement(s.mode.startsWith('replay') ? 'span' : 'a'), detail = document.createElement('small');
      title.className='obs-proof-label';
      if (title.tagName === 'A') title.href=`/share/${p.id}`;
      text(title, `${p.block ? '✦' : '·'} Share ${fmt(p.height)}`);
      text(detail, `${short(p.miner)} / ${p.tuple}-tuple / ${p.bits} bits`);
      li.append(title, detail);
      if (p.claims) { const gap=document.createElement('small'); gap.className='obs-gap'; text(gap,`${p.claims} verified gap claim${p.claims===1?'':'s'}`); li.append(gap); }
      journal.append(li);
    }
    if (!proofs.length) { const li=document.createElement('li'); li.className='obs-note'; text(li,'No committed proofs loaded.'); journal.append(li); }
    if (event && event.kind!=='telemetry') {
      const replay = event.replay || s.mode.startsWith('replay');
      text(el('event-note'), event.kind === 'reorg' ? `Canonical branch changed. ${(event.removed||[]).length} recent proofs retracted.` : event.kind === 'reset' ? 'Recent history synchronized. No new discovery animation.' : replay ? 'Historical updates · no live discovery claims.' : 'New canonical proofs · independently checked and committed.');
      if (event.kind === 'reset' || event.kind === 'reorg' || !s.ready) rings = [];
      if (!replay && !reduced.matches && event.kind !== 'reset') {
        const added=new Set(event.added || []);
        for (const p of proofs) if (added.has(p.id)) rings.push({miner:p.miner, start:performance.now(), gap:p.claims>0});
        rings=rings.slice(-32);
      }
    }
    if (s.mode.startsWith('replay')) text(el('event-note'), 'Historical playback from a local proof fixture. No live network or payments.');
    if (peerMode) renderPeers(s.telemetry,event);
    updateStatus(); requestDraw();
  }
  function renderPeers(t,event) {
    peerLinks=peerPairs(t.links);
    sources=t.nodes.map(n=>({id:n.id,pos:position(n.id),count:peerLinks.filter(l=>l.observer===n.id||l.peer===n.id).length,claims:n.observer?0:1,observer:n.observer,stale:!n.active,seenAt:Date.parse(n.seen_at)}));
    const observers=t.nodes.filter(n=>n.observer), heights=observers.filter(n=>n.height!==undefined).map(n=>n.height);
    text(el('height-label'),'Highest local height');text(el('sources-label'),'Peer identities');text(el('proofs-label'),'Observed peer pairs');text(el('claims-label'),'Local observers');
    text(el('height'),heights.length?fmt(Math.max(...heights)):'—');text(el('sources'),fmt(t.nodes.length));text(el('proofs'),fmt(peerLinks.filter(l=>l.active).length));text(el('claims'),fmt(observers.length));
    el('empty').hidden=t.nodes.length>0;text(el('empty'),'Waiting for authenticated node observations.');
    text(el('caption'),'Stars are authenticated peer identities reported by local nodes. Lines combine reports and parallel sessions for each peer pair; dim lines are stale. RTT is a passive TCP measurement. Animation is slowed for visibility.');
    text(el('source-title'),'Among the peers');text(el('source-kind'),'NODE IDENTITIES · SEPARATE FROM PAYOUTS');
    text(el('reading'),'Gold lights are local reporting nodes; teal lights are their authenticated peers. A pulse marks receipt or a completed local socket write, not remote proof acceptance. Historical catchup does not flare.');
    el('legend').innerHTML='<i class="obs-key gold"></i> Local node <i class="obs-key teal"></i> Authenticated peer';
    canvas.setAttribute('aria-label','Rotatable celestial sphere of authenticated peer identities and observed local links. Drag or use arrow keys. The peer list provides the same identities.');
    text(el('activity-title'),'Propagation journal');
    const journal=el('journal');journal.setAttribute('aria-label','Local proof propagation observations');journal.replaceChildren();
    const labels={received:'Received',accepted:'Accepted locally',checked:'Checked from peer',duplicate:'Duplicate',orphan:'Missing parent',rejected:'Rejected',queued:'Queued for peer',written:'Written to socket',local_error:'Local I/O error'};
    for (const trace of [...t.traces].reverse().slice(0,18)) {
      const li=document.createElement('li'),title=document.createElement('span'),detail=document.createElement('small');title.className='obs-proof-label';
      text(title,`${labels[trace.kind]||trace.kind} · ${fmt(trace.height)}`);title.title=trace.proof;
      text(detail,`${trace.observer.slice(0,8)}${trace.peer?' ↔ '+trace.peer.slice(0,8):''} / ${trace.proof.slice(0,8)}${trace.replay?' / historical':''}`);li.append(title,detail);journal.append(li);
    }
    if (!t.traces.length) {const li=document.createElement('li');li.className='obs-note';text(li,'No proof traffic observed yet.');journal.append(li);}
    text(el('event-note'),t.loss?'Observation loss detected. Missing events and routes remain unknown.':'Observed locally: received → checked → queued → written. Cross-node timing is not inferred.');
    const list=el('source-list');list.replaceChildren();
    for(const node of t.nodes) {
      const li=document.createElement('li'),code=document.createElement('code'),detail=document.createElement('small');text(code,short(node.id));code.title=node.id;
      const links=peerLinks.filter(l=>l.observer===node.id||l.peer===node.id),rtt=t.links.find(l=>l.observer===node.id && l.rtt_us!==undefined);
      text(detail,`${node.observer?node.mining===undefined?'Local node':node.mining?'Local miner':'Local validator':'Authenticated peer'} · ${links.length} neighbor${links.length===1?'':'s'}${rtt?' · TCP RTT '+(rtt.rtt_us/1000).toFixed(2)+'ms':''}${node.active?'':' · stale'}`);li.append(code,detail);list.append(li);
    }
    const reset=!seenTraces.size || event?.kind==='reset';
    if(reset){flows=[];rings=[];}
    for(const trace of t.traces) {
      const key=`${trace.observer}:${trace.boot}:${trace.sequence}`;
      if(!reset && event?.kind==='telemetry' && !trace.replay && !reduced.matches && !seenTraces.has(key)) {
        if(trace.kind==='received'||trace.kind==='written') flows.push({from:trace.kind==='received'?trace.peer:trace.observer,to:trace.kind==='received'?trace.observer:trace.peer,start:performance.now()});
        if(trace.kind==='accepted') rings.push({miner:trace.observer,start:performance.now(),gap:false});
      }
      seenTraces.add(key);
    }
    if(seenTraces.size>128) seenTraces=new Set([...seenTraces].slice(-128));
    flows=flows.slice(-32);rings=rings.slice(-32);
  }
  function project(v) {
    const x=v[0]*Math.cos(angle)+v[2]*Math.sin(angle), z=-v[0]*Math.sin(angle)+v[2]*Math.cos(angle);
    return [x, v[1]*Math.cos(tilt)-z*Math.sin(tilt), v[1]*Math.sin(tilt)+z*Math.cos(tilt)];
  }
  function draw(now) {
    raf=0;
    if (document.hidden) { lastFrame=0; return; }
    const dt=Math.min((now-lastFrame)/1000, .05); lastFrame=now;
    if (!paused && !dragging) angle += dt*.035;
    const box=canvas.getBoundingClientRect(), dpr=Math.min(devicePixelRatio||1,2);
    if (canvas.width!==Math.round(box.width*dpr) || canvas.height!==Math.round(box.height*dpr)) { canvas.width=Math.round(box.width*dpr);canvas.height=Math.round(box.height*dpr); }
    ctx.setTransform(dpr,0,0,dpr,0,0); ctx.clearRect(0,0,box.width,box.height);
    const cx=box.width/2, cy=box.height/2, radius=Math.min(box.width,box.height)*.36;
    // Faint decorative background is not network telemetry.
    for(let i=0;i<90;i++) { const x=hash(`sky-x${i}`)%10000/10000*box.width, y=hash(`sky-y${i}`)%10000/10000*box.height;ctx.fillStyle='#839bad40';ctx.fillRect(x,y,1,1); }
    function line(points) {
      for(let i=1;i<points.length;i++) { const a=project(points[i-1]),b=project(points[i]); ctx.strokeStyle=b[2]<0?'#577c8b22':'#729ba847';ctx.lineWidth=.7;ctx.beginPath();ctx.moveTo(cx+a[0]*radius,cy+a[1]*radius);ctx.lineTo(cx+b[0]*radius,cy+b[1]*radius);ctx.stroke(); }
    }
    for(let lat=-60;lat<=60;lat+=30) { const y=Math.sin(lat*Math.PI/180),r=Math.cos(lat*Math.PI/180),points=[];for(let i=0;i<=96;i++) {const a=i/96*Math.PI*2;points.push([r*Math.cos(a),y,r*Math.sin(a)]);}line(points); }
    for(let lon=0;lon<180;lon+=30) {const a=lon*Math.PI/180,points=[];for(let i=0;i<=96;i++){const t=i/96*Math.PI*2;points.push([Math.cos(t)*Math.cos(a),Math.sin(t),Math.cos(t)*Math.sin(a)]);}line(points);}
    ctx.strokeStyle='#729ba847';ctx.lineWidth=1;ctx.beginPath();ctx.arc(cx,cy,radius,0,Math.PI*2);ctx.stroke();
    function arcPoint(a,b,t) {
      const dot=Math.max(-1,Math.min(1,a.reduce((n,x,i)=>n+x*b[i],0))),theta=Math.acos(dot);
      if(theta<.00001)return a;
      if(Math.PI-theta<.00001){let p=[-a[1],a[0],0];let norm=Math.hypot(...p);if(norm<.00001){p=[1,0,0];norm=1;}return a.map((v,i)=>v*Math.cos(Math.PI*t)+p[i]/norm*Math.sin(Math.PI*t));}
      return a.map((v,i)=>(v*Math.sin((1-t)*theta)+b[i]*Math.sin(t*theta))/Math.sin(theta));
    }
    if(peerMode) {
      const points=new Map(sources.map(s=>[s.id,s.pos]));
      for(const edge of peerLinks) {
        const a=points.get(edge.observer),b=points.get(edge.peer);if(!a||!b)continue;
        const path=[];for(let i=0;i<=40;i++)path.push(arcPoint(a,b,i/40));
        const fresh=edge.active && streamConnected && Date.now()-Date.parse(edge.seen_at)<15000;
        ctx.save();ctx.globalAlpha=fresh?.75:.2;ctx.setLineDash(fresh?[]:[3,5]);
        for(let i=1;i<path.length;i++){const x=project(path[i-1]),y=project(path[i]);ctx.strokeStyle=y[2]<0?'#8ddbc74a':'#8ddbc7a0';ctx.lineWidth=1;ctx.beginPath();ctx.moveTo(cx+x[0]*radius,cy+x[1]*radius);ctx.lineTo(cx+y[0]*radius,cy+y[1]*radius);ctx.stroke();}
        ctx.restore();
      }
      for(const flow of flows) {const a=points.get(flow.from),b=points.get(flow.to),t=(now-flow.start)/1500;if(!a||!b||t>1)continue;const p=project(arcPoint(a,b,t));ctx.fillStyle='#e8fff9';ctx.beginPath();ctx.arc(cx+p[0]*radius,cy+p[1]*radius,3,0,Math.PI*2);ctx.fill();}
      flows=flows.filter(f=>now-f.start<1500);
    }
    for(const source of [...sources].sort((a,b)=>project(a.pos)[2]-project(b.pos)[2])) {
      const p=project(source.pos),x=cx+p[0]*radius,y=cy+p[1]*radius,front=p[2]>=0;
      const color=source.claims?'#8ddbc7':'#f3d995', r=2+Math.sqrt(source.count)*.65;
      const stale=source.stale || (peerMode && (!streamConnected || Date.now()-source.seenAt>15000));
      ctx.globalAlpha=(front?1:.35)*(stale?.35:1);
      const glow=ctx.createRadialGradient(x,y,0,x,y,r*5);glow.addColorStop(0,`${color}55`);glow.addColorStop(1,`${color}00`);ctx.fillStyle=glow;ctx.beginPath();ctx.arc(x,y,r*5,0,Math.PI*2);ctx.fill();
      ctx.fillStyle=color;ctx.beginPath();ctx.arc(x,y,r,0,Math.PI*2);ctx.fill();
      ctx.font='10px ui-monospace, monospace';ctx.fillStyle=front?'#e8eef2':'#9fb4c7';ctx.fillText(source.id.slice(0,8),x+12,y-10);
      for(const ring of rings) if(ring.miner===source.id) { const progress=(now-ring.start)/2200;if(progress<1) {ctx.globalAlpha=(1-progress)*(front?1:.35);ctx.strokeStyle=ring.gap?'#8ddbc7':'#f3d995';ctx.beginPath();ctx.arc(x,y,r+progress*35,0,Math.PI*2);ctx.stroke();} }
      ctx.globalAlpha=1;
    }
    rings=rings.filter(r=>now-r.start<2200);
    if (!paused || rings.length || flows.length || dragging) requestDraw();
  }
  function requestDraw() { if(ctx && !raf && !document.hidden) raf=requestAnimationFrame(draw); }
  function motion() { text(el('motion'),paused?'Resume rotation':'Pause rotation');el('motion').setAttribute('aria-pressed',String(paused)); }
  el('motion').addEventListener('click',()=>{paused=!paused;motion();requestDraw();});
  el('peers').addEventListener('click',()=>{viewChoice='peers';render(state,null);});
  el('discoveries').addEventListener('click',()=>{viewChoice='discoveries';render(state,null);});
  el('reset').addEventListener('click',()=>{angle=0;tilt=-.2;requestDraw();});
  canvas.addEventListener('pointerdown',e=>{dragging=true;lastX=e.clientX;lastY=e.clientY;canvas.setPointerCapture(e.pointerId);requestDraw();});
  canvas.addEventListener('pointermove',e=>{if(!dragging)return;angle+=(e.clientX-lastX)*.007;tilt=Math.max(-1,Math.min(1,tilt+(e.clientY-lastY)*.004));lastX=e.clientX;lastY=e.clientY;requestDraw();});
  canvas.addEventListener('pointerup',()=>{dragging=false;});canvas.addEventListener('pointercancel',()=>{dragging=false;});
  canvas.addEventListener('keydown',e=>{if(!['ArrowLeft','ArrowRight','ArrowUp','ArrowDown'].includes(e.key))return;e.preventDefault();angle+=e.key==='ArrowLeft'?-.15:e.key==='ArrowRight'?.15:0;tilt=Math.max(-1,Math.min(1,tilt+(e.key==='ArrowUp'?-.1:e.key==='ArrowDown'?.1:0)));requestDraw();});
  reduced.addEventListener('change',()=>{paused=reduced.matches;motion();requestDraw();});
  new ResizeObserver(requestDraw).observe(canvas);document.addEventListener('visibilitychange',()=>{lastFrame=0;requestDraw();});
  let retry, hidden = false;
  function reconnect() {
    clearTimeout(retry);
    if (!hidden) retry = setTimeout(connect, 15000 + Math.random() * 3000);
  }
  addEventListener('pagehide',()=>{hidden=true;clearTimeout(retry);stream?.close();});
  addEventListener('pageshow',e=>{if(e.persisted){hidden=false;connect();}});
  setInterval(updateStatus,1000); motion(); requestDraw();
  async function connect() {
    try {
      const response=await fetch('/api/observatory/snapshot',{cache:'no-store'});
      if(!response.ok)throw Error('Observer unavailable');
      const initial=await response.json(); if(hidden)return; stream?.close(); render(initial);
      stream=new EventSource(`/api/observatory/events?after=${encodeURIComponent(initial.cursor)}`);
      stream.onopen=()=>{streamConnected=true;receivedAt=Date.now();updateStatus();};
      stream.onerror=()=>{
        streamConnected=false; updateStatus();
        // HTTP 503 at the subscriber limit can permanently close EventSource.
        if (stream.readyState===EventSource.CLOSED) reconnect();
      };
      for(const kind of ['reset','canonical','reorg','status','unavailable','heartbeat','telemetry']) stream.addEventListener(kind,e=>{
        try {const event=JSON.parse(e.data);streamConnected=true;render(event.state, ['heartbeat','status'].includes(kind)?null:event);}catch {streamConnected=false;updateStatus();}
      });
    } catch { text(el('status'),'Observer unavailable · retrying');root.dataset.state='stale';reconnect(); }
  }
  connect();
})();
