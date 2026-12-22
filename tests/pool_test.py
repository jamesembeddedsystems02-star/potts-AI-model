import subprocess,json,time,os,shutil,urllib.request,threading,sys,http.server,signal
H=os.path.dirname(os.path.abspath(__file__));os.chdir(H);ENG=H+'/../engine/linux';R=H+'/run';shutil.rmtree(R,ignore_errors=True);PORT=7801
ok=bad=0
def check(n,c,x=''):
    global ok,bad
    if c: ok+=1
    else: bad+=1
    print(('PASS ' if c else 'FAIL ')+n,x if not c else '',flush=True)
class N:
    def __init__(s,name,ui,model=None):
        s.name,s.ui=name,ui;s.dir=f'{R}/{name}';os.makedirs(s.dir+'/models',exist_ok=True)
        if model: os.link(model,s.dir+'/models/'+os.path.basename(model))
    def start(s):
        env=dict(os.environ,HTTPS_PROXY='http://127.0.0.1:1')  # no internet
        s.p=subprocess.Popen(['./potts','-data',s.dir,'-engine',ENG,'-ui',f'127.0.0.1:{s.ui}','-port',str(PORT),'-headless','-platform','android' if s.name=='phone' else 'linux','-token','tok','-name',s.name,'-stdin-guard','-threads','1'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=open(s.dir+'.log','w'),env=env)
        s.p.stdout.readline()
        if s.name=='phone': s.do('device',IPs=['127.0.0.1'],Battery=80,Charging=False,Metered=False,Heat=0)
    def rq(s,path,body=None,h={},t=60):
        r=urllib.request.Request(f'http://127.0.0.1:{s.ui}{path}',data=None if body is None else (body if type(body) is bytes else json.dumps(body).encode()),headers={'X-Potts':'tok',**h})
        try:
            with urllib.request.urlopen(r,timeout=t) as f: return f.status,f.read().decode()
        except urllib.error.HTTPError as e: return e.code,e.read().decode()
    def st(s): return json.loads(s.rq('/api/state')[1])
    def do(s,w,**b): return s.rq('/api/do/'+w,b)
    def chat(s,msg='hello',n=20,**k):
        c,b=s.rq('/api/chat',{'messages':[{'role':'user','content':msg}],'max_tokens':n,**k},t=120); return [json.loads(l) for l in b.splitlines()] if c==200 else b
def wait(f,t=40):
    e=time.time()+t
    while time.time()<e:
        try:
            v=f()
            if v: return v
        except Exception: pass
        time.sleep(.3)
    return None
def eng(n): return n.st()['self']['engine']=='ready'
pc=N('pc',7811,'big.gguf');ph=N('phone',7812,'small.gguf');tb=N('tablet',7813,'small.gguf')
for n in(pc,ph,tb): n.start()
try:
    check('engines start',wait(lambda:all(eng(n) for n in(pc,ph,tb))))
    check('speed self-test',wait(lambda:pc.st().get('speed',0)>0),pc.st().get('speed'))
    e=ph.chat();check('offline chat alone',e[-1].get('done') and e[0]['node']=='phone',e)
    check('no token refused',pc.rq('/api/state',h={'X-Potts':'x'})[0]==403)
    check('wrong host refused',pc.rq('/',h={'Host':'evil.com'})[0]==403)
    check('cross-origin post refused',pc.rq('/api/do/host',{},h={'Origin':'http://evil.com'})[0]==403)
    check('host pool',pc.do('host')[0]==200)
    for n in(ph,tb):
        c=n.do('pair',Addr=f'127.0.0.1:{PORT}');check(f'{n.name} asks to pair',c[0]==200,c)
        p=wait(lambda:pc.st().get('pending'));j=n.st()['joining'];check('codes match on both',p and p[0]['code']==j['code'] and len(j['code'])==6,(p,j))
        n.do('confirm',OK=True);pc.do('answer',ID=p[0]['id'],OK=True);check(f'{n.name} online',wait(lambda:n.st().get('member',{}).get('online')))
    check('pool shows 3',wait(lambda:len(pc.st()['pool']['nodes'])==3 and len(ph.st()['pool']['nodes'])==3))
    check('keys hidden from members','key' not in json.dumps(ph.st()['pool']['nodes']).lower())
    e=ph.chat(smart=True);check('phone gets answer from PC (smart)',e[0]['node']=='pc' and e[-1].get('done'),e[:1])
    res=[];T=[threading.Thread(target=lambda:res.append(ph.chat('tell me',60))) for _ in range(12)];[t.start() for t in T];[t.join() for t in T]
    used={r[-1].get('node') for r in res};check('12 parallel jobs use all 3 devices',len(used)==3 and all(r[-1].get('done') for r in res),used)
    # failover: kill the device mid-answer
    pc.do('delete',File='nothing');out=[]
    def long(): out.append(pc.chat('long story',1500,smart=False))
    tps={n['name']:n['tps'] for n in pc.st()['pool']['nodes']}
    T=[threading.Thread(target=long) for _ in range(3)];[t.start() for t in T]
    wait(lambda:any(x['name']=='tablet' and x['jobs'] for x in pc.st()['pool']['nodes']));time.sleep(.3);tb.p.kill();[t.join() for t in T]
    moved=[o for o in out if any('reset' in x for x in o)];check('device killed mid-answer: jobs still finish',len(out)==3 and all(o[-1].get('done') for o in out),[o[-1] for o in out]);check('  and one was moved',len(moved)>=1)
    time.sleep(.5);check('engine dies with its app',subprocess.run('pgrep -af "run/tablet"',shell=True,capture_output=True,text=True).stdout.count('llama-server')<=0,)
    check('pool notices',wait(lambda:len(pc.st()['pool']['nodes'])==2))
    tb.start();check('device rejoins by itself',wait(lambda:len(pc.st()['pool']['nodes'])==3))
    wait(lambda:eng(tb))
    # combined
    ids=[n['id'] for n in pc.st()['pool']['nodes'] if not n['host']]
    c=pc.do('split',File='big.gguf',IDs=ids);check('combine starts',c[0]==200,c)
    r=wait(lambda:pc.st()['pool'].get('split',{}).get('state')=='ready',60);check('one model across 3 devices ready',r,pc.st()['pool'].get('split'))
    if r:
        e=ph.chat('hi',30);check('combined model answers',type(e) is list and e[-1].get('done'),e[-1:]);print('   ',pc.st()['pool']['split']['note'])
        tb.p.kill();check('combined: device lost, falls back',wait(lambda:pc.st()['pool'].get('split',{}).get('state')=='ended' and eng(pc),40),pc.st()['pool'].get('split'))
        e=ph.chat('hi',10);check('answers after fallback',e[-1].get('done'),e[-1:])
    else: pc.do('unsplit')
    # gateway
    class H(http.server.BaseHTTPRequestHandler):
        mode='ok'
        def log_message(s,*a):pass
        def do_GET(s): s.send_response(200);s.end_headers();s.wfile.write(b'{"data":[{"id":"auto"}]}')
        def do_POST(s):
            s.rfile.read(int(s.headers['Content-Length']))
            if H.mode=='429': s.send_response(429);s.end_headers();return
            s.send_response(200);s.end_headers();s.wfile.write(b'data: {"choices":[{"delta":{"content":"from cloud"}}]}\n\ndata: [DONE]\n\n')
    try:
        hs=http.server.ThreadingHTTPServer(('127.0.0.1',20128),H);threading.Thread(target=hs.serve_forever,daemon=True).start()
        check('OmniRoute found by itself',wait(lambda:pc.st()['omni'],20));e=pc.chat(online=True);check('online answer',any(x.get('text')=='from cloud' for x in e),e)
        c=ph.chat(online=True);check('phone cannot use it unless shared',any('does not share' in x.get('note','') for x in c) and c[-1].get('done'),c[-1:])
        pc.do('sharegw',OK=True);c=ph.chat(online=True);check('phone uses it when shared',any(x.get('text')=='from cloud' for x in c))
        H.mode='429';e=pc.chat(online=True);check('limit reached: local model answers',e[-1].get('done') and not e[-1].get('online') and any(x.get('reset') for x in e),e[:3])
    except OSError as x: check('gateway test',False,x)
    a=pc.st();k=a['apiKey'];c=pc.rq('/v1/chat/completions',{'messages':[{'role':'user','content':'x'}],'max_tokens':5},{'Authorization':'Bearer '+k});check('OpenAI API works',c[0]==200 and json.loads(c[1])['choices'],c);check('OpenAI API needs key',pc.rq('/v1/chat/completions',{})[0]==401)
    c=ph.rq('/api/import?name=bad.gguf',b'nonsense');check('bad model file refused',c[0]==400,c);c=ph.rq('/api/import?name=..%2F..%2Fnew.gguf',open('small.gguf','rb').read());check('import works, path stays inside',c[0]==200 and os.path.exists(ph.dir+'/models/new.gguf'),c)
    ph.do('device',IPs=[],Battery=80,Charging=False,Metered=False,Heat=3);wait(lambda:[n for n in pc.st()['pool']['nodes'] if n['name']=='phone'][0]['heat']==3);b4=[n for n in pc.st()['pool']['nodes'] if n['name']=='phone'][0]['total'];[pc.chat('x',5) for _ in range(4)];check('hot phone gets no pool work',[n for n in pc.st()['pool']['nodes'] if n['name']=='phone'][0]['total']==b4);ph.do('device',IPs=[],Battery=80,Charging=False,Metered=False,Heat=0)
    # host gone → phone alone; forget
    fp=[i for i,n in pc.st()['trusted'].items() if n=='phone'][0];pc.do('forget',ID=fp);check('removed device is cut off',wait(lambda:not ph.st()['member']['online']) and not wait(lambda:ph.st()['member']['online'],5))
    check('phone still answers alone',wait(lambda:eng(ph)) and ph.chat()[-1].get('done'))
finally:
    for n in(pc,ph,tb):
        try:n.p.stdin.close();n.p.wait(8)
        except Exception as x: print('exit',n.name,x);n.p.kill()
time.sleep(.5);l=subprocess.run('pgrep -f "engine/linux"',shell=True,capture_output=True,text=True).stdout.split();check('nothing left running after close',len(l)<=1,l)
print(ok,'passed',bad,'failed')
