"""Library, sign-in and automatic installs against local stand-ins for Hugging Face and OpenRouter.
Build first: go build -ldflags "-X main.hfURL=http://127.0.0.1:7841 -X main.orURL=http://127.0.0.1:7841" -o ../tests/potts_lib ."""
import subprocess,os,time,json,hashlib,threading,http.server,urllib.parse,urllib.request,base64
from playwright.sync_api import sync_playwright
H=os.path.dirname(os.path.abspath(__file__));os.chdir(H);d=H+'/run/l%d'%time.time();os.makedirs(d+'/models')
G=open('small.gguf','rb').read()+b'\0'*(3<<20);SHA=hashlib.sha256(G).hexdigest();LOG=[];CH={};PAID=[]
class S(http.server.BaseHTTPRequestHandler):
    protocol_version='HTTP/1.1'
    def log_message(s,*a):pass
    def j(s,o,c=200):
        b=json.dumps(o).encode();s.send_response(c);s.send_header('Content-Length',str(len(b)));s.end_headers();s.wfile.write(b)
    def file(s,body):
        a=int((s.headers.get('Range')or'bytes=0-')[6:-1]);b=G[a:]
        s.send_response(206 if a else 200);s.send_header('X-Linked-Etag','"%s"'%(SHA if 'bad' not in s.path else '0'*64));s.send_header('Content-Length',str(len(b)));s.end_headers()
        if body:
            for i in range(0,len(b),1<<20): s.wfile.write(b[i:i+(1<<20)]);time.sleep(.01)
    def do_HEAD(s): s.file(0)
    def do_GET(s):
        p=urllib.parse.urlparse(s.path);LOG.append(s.path)
        if p.path=='/api/models': return s.j([{'id':'nice/Tiny-GGUF','downloads':5,'gated':False,'tags':['gguf','license:mit','base_model:quantized:big/Original'],'pipeline_tag':'text-generation'},{'id':'v/Voice-GGUF','tags':['gguf'],'pipeline_tag':'text-to-speech'},{'id':'x/Other-GGUF','downloads':1,'tags':['gguf','base_model:quantized:z/Else']},{'id':'lock/Up-GGUF','downloads':4,'gated':'manual','tags':[]},{'id':'<img src=x onerror=alert(1)>/x','tags':[]}])
        if p.path=='/api/models/big/Original': return s.j({'id':'big/Original','tags':['safetensors']})
        if p.path=='/api/models/nice/Tiny-GGUF': return s.j({'id':'nice/Tiny-GGUF','downloads':5,'tags':['gguf'],'pipeline_tag':'text-generation'})
        if '/tree/main' in p.path: return s.j([{'type':'file','path':'q/tiny-Q4_0.gguf','size':len(G),'lfs':{'oid':SHA}},{'type':'file','path':'huge-Q8_0.gguf','size':10**12,'lfs':{'oid':SHA}},{'type':'file','path':'mmproj-x.gguf','size':5,'lfs':{'oid':SHA}},{'type':'file','path':'../evil.gguf','size':5,'lfs':{'oid':SHA}}])
        if '/resolve/main/' in p.path: return s.file(1)
        if p.path=='/api/v1/models': return s.j({'data':[{'id':'big/One:free','name':'Big: One (free)','hugging_face_id':'big/Original','created':2,'context_length':200000,'description':'Very large. x','pricing':{'prompt':'0','completion':'0'}},{'id':'big/Two:free','name':'Two (free)','created':1,'context_length':9000,'pricing':{'prompt':'0','completion':'0'}},{'id':'big/Paid','name':'Paid','created':3,'pricing':{'prompt':'0.1','completion':'1'}},{'id':'big/Trick:free','name':'Trick','created':9,'pricing':{'prompt':'0.01','completion':'0'}}]})
        s.j({},404)
    def do_POST(s):
        b=json.loads(s.rfile.read(int(s.headers['Content-Length'])))
        if s.path=='/api/v1/auth/keys':
            ok=b['code']=='good' and base64.urlsafe_b64encode(hashlib.sha256(b['code_verifier'].encode()).digest()).decode().rstrip('=')==CH.get('c');return s.j({'key':'sk-secret'} if ok else {},200 if ok else 403)
        if s.path=='/api/v1/chat/completions':
            PAID.append(b['model'])
            if CH.get('limit'): return s.j({},429)
            t=('data: '+json.dumps({'choices':[{'delta':{'content':'cloud '+b['model']},'finish_reason':'stop'}]})+'\n\ndata: [DONE]\n\n').encode();s.send_response(200 if s.headers['Authorization']=='Bearer sk-secret' else 401);s.send_header('Content-Length',str(len(t)));s.end_headers();s.wfile.write(t)
srv=http.server.ThreadingHTTPServer(('127.0.0.1',7841),S);threading.Thread(target=srv.serve_forever,daemon=True).start()
env={k:v for k,v in os.environ.items() if 'proxy' not in k.lower()}
p0=subprocess.Popen(['./potts_lib','-data',d,'-engine',H+'/fake_engine','-ui','127.0.0.1:7842','-headless','-token','tok','-stdin-guard','-platform','windows'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=open(d+'/log','w'),env=env);p0.stdout.readline()
ok=bad=0
def ck(n,c,x=''):
    global ok,bad;ok+=bool(c);bad+=not c;print('PASS' if c else 'FAIL',n,'' if c else x,flush=True)
def api(p,b=None):
    r=urllib.request.Request('http://127.0.0.1:7842'+p,data=None if b is None else json.dumps(b).encode(),headers={'X-Potts':'tok'})
    try: return urllib.request.build_opener(urllib.request.ProxyHandler({})).open(r,timeout=30).read().decode('utf-8','replace')
    except urllib.error.HTTPError as e: return 'ERR '+e.read().decode()
st=lambda:json.loads(api('/api/state'))
def wait(f,t=25):
    e=time.time()+t
    while time.time()<e:
        if f(): return True
        time.sleep(.3)
have=lambda f:any(m['file']==f and m['have'] for m in st()['models'])
try:
  ck('guest: light model arrives by itself',wait(lambda:have('Qwen3.5-0.8B-Q4_0.gguf') and st()['self']['engine']=='ready'),st().get('download'))
  with sync_playwright() as p:
    b=p.chromium.launch();c=b.new_context(viewport={'width':390,'height':800},device_scale_factor=1.5,is_mobile=True,has_touch=True);g=c.new_page();er=[];g.on('pageerror',lambda e:er.append(str(e)));g.on('dialog',lambda x:x.accept());g.goto('http://127.0.0.1:7842/?k=tok');time.sleep(2)
    g.click('nav >> text=Library');time.sleep(1);g.screenshot(path=d+'/1.png')
    g.fill('#hq','tiny');g.click('#hgo');time.sleep(1.5);ck('Hugging Face search, unsafe name dropped',g.locator('#hres .card').count()==3 and not er)
    g.click('[data-hf="nice/Tiny-GGUF"]');time.sleep(1.5);t=g.locator('#hres').inner_text();ck('sizes: too large marked, helper files hidden','Too large' in t and 'mmproj' not in t and 'evil' not in t,t);g.screenshot(path=d+'/2.png')
    g.click('[data-hadd]');ck('installed from Hugging Face',wait(lambda:have('tiny-Q4_0.gguf')))
    time.sleep(2);g.click('[data-del="tiny-Q4_0.gguf"]');ck('uninstalled, file gone',wait(lambda:not have('tiny-Q4_0.gguf')) and not os.path.exists(d+'/models/tiny-Q4_0.gguf'))
    ck('a model is active again',wait(lambda:st()['self']['engine']=='ready'))
    g.click('[data-l=skills]');time.sleep(.5);n=g.locator('#sinst .card').count();g.locator('#sfree button').first.click();time.sleep(2);ck('skill installed',g.locator('#sinst .card').count()==n+1);g.screenshot(path=d+'/3.png')
    g.fill('#kn','Pirate');g.fill('#kt','Talk like a pirate');g.click('#kadd');time.sleep(2);ck('own skill added',g.locator('#sinst >> text=Pirate').count()==1)
    g.click('[data-skill=story]');g.fill('#q','a fox');g.click('#send');time.sleep(2);ck('story skill used in chat','SKILL' in g.evaluate('msgs[1].content'))
    ck('writing model installs by itself',wait(lambda:any(m['file'] in('Qwen3.5-2B-Q4_0.gguf','Qwen3.5-4B-Q4_0.gguf') and m['have'] for m in st()['models'])),st().get('download'))
    time.sleep(2);g.click('[data-say="1"]');time.sleep(1);ck('voice model installs by itself',wait(lambda:have('ZONOS3-Mini.Q4_0.gguf')),st().get('download'))
    w=api('/api/speak',{'Text':'नमस्ते','Lang':'hi'});ck('reads aloud',w.startswith('RIFF') or 'RIFF' in w[:8],w[:80]);ck('Hindi voice chosen','Asha_hi' in open('fake_engine/log.jsonl').read())
    api('/api/do/codemode',{'OK':True});api('/api/do/need',{'Text':'code'});ck('coding model installs by itself',wait(lambda:have('qwen2.5-coder-1.5b-instruct-q4_0.gguf') or have('Qwen3.5-4B-Q4_0.gguf')))
    api('/api/do/delete',{'File':'ZONOS3-Mini.Q4_0.gguf'});ck('voice uninstall removes both files',not [f for f in os.listdir(d+'/models') if 'ZONOS' in f]);ck('refused model does not return',json.loads(api('/api/do/need',{'Text':'voice'}))['note']=='')
    g.click('nav >> text=Chat');g.click('#clear');g.click('[data-m=code]');g.fill('#q','python script');g.fill('#q','split app');g.click('#send');[time.sleep(.3) for _ in range(60) if g.evaluate('!!busy')];g.click('[data-inst]');time.sleep(2)
    g.click('nav >> text=Library');g.click('[data-l=apps]');time.sleep(1);g.click('[data-app]');time.sleep(1.5);ck('plugin installed and runs',g.frame_locator('#vf').locator('#o').inner_text()=='joined');g.click('#vx');g.click('#ainst .x');time.sleep(2);ck('plugin uninstalled',not os.listdir(d+'/apps'))
    g.click('[data-l=large]');time.sleep(2);t=g.locator('#lres').inner_text();ck('large list: only truly free, locked before sign-in','Big: One' in t and 'Paid' not in t and 'Trick' not in t and 'After sign-in' in t,t);g.screenshot(path=d+'/4.png')
    u=json.loads(api('/api/do/cloud-login',{}))['url'];q=dict(urllib.parse.parse_qsl(urllib.parse.urlparse(u).query));CH['c']=q['code_challenge']
    x=c.new_page();x.goto(q['callback_url']+'?code=good&state='+q['state']);ck('sign-in completes','You are signed in' in x.inner_text('body'));x.goto(q['callback_url']+'?code=good&state='+q['state']);ck('sign-in link works once','no longer valid' in x.inner_text('body'))
    time.sleep(2);g.bring_to_front();g.click('[data-do="cloud-use"]');time.sleep(2);g.screenshot(path=d+'/5.png');ck('key never shown to the page','sk-secret' not in api('/api/state'))
    g.click('nav >> text=Chat');g.click('#clear');g.click('[data-m=online]');g.fill('#q','hi');g.click('#send');time.sleep(2.5);ck('large model answers','cloud big/Two:free' in g.evaluate('msgs[1].content'),g.evaluate('msgs[1]'));ck('paid model refused','only free' in api('/api/do/cloud-use',{'ID':'big/Paid'}))
    say=lambda q:(g.click('nav >> text=Chat'),g.click('#clear'),g.fill('#q',q),g.click('#send'),time.sleep(2.5),g.evaluate('msgs[1].content+" | "+msgs[1].by'))[-1]
    g.click('nav >> text=Library');g.click('[data-l=models]');g.fill('#hq','https://huggingface.co/big/Original');g.click('#hgo');time.sleep(1.5);t=g.locator('#hres').inner_text();ck('pasted original shows its installable version only','Tiny-GGUF' in t and 'Other' not in t and 'Voice' not in t,t);g.locator('#hres').scroll_into_view_if_needed();g.screenshot(path=d+'/6.png')
    g.click('[data-hf]');time.sleep(1.5);g.locator('#hres [data-colab]').nth(1).click();time.sleep(.5);g.screenshot(path=d+'/8.png')
    with g.expect_download() as dl: g.click('[data-cb=save]')
    nb=json.load(open(dl.value.path()));cells=[''.join(c['source']) for c in nb['cells'] if c['cell_type']=='code'];ok3=1
    for x in cells: compile(x,'cell','exec')
    ck('Colab notebook has the model and valid code',dl.value.suggested_filename.endswith('.ipynb') and 'hf.co/nice/Tiny-GGUF:Q4_0' in cells[0] and nb['metadata']['accelerator']=='GPU',cells[0][:200])
    import builtins,io,contextlib
    class O(http.server.BaseHTTPRequestHandler):
        def log_message(s,*a):pass
        def do_POST(s):
            b=json.loads(s.rfile.read(int(s.headers['Content-Length'])));s.send_response(200);s.end_headers();[s.wfile.write(json.dumps({'message':{'content':t}}).encode()+b'\n') for t in ('n=',str(len(b['messages'])),' '+b['model'])]
    try:
        os_=http.server.ThreadingHTTPServer(('127.0.0.1',11434),O);threading.Thread(target=os_.serve_forever,daemon=True).start();qs=iter(['hi','again','new','x','stop']);out=io.StringIO();gl={'MODEL':'M','json':json,'urllib':urllib,'input':lambda _:next(qs)};old={k:os.environ.pop(k) for k in list(os.environ) if 'proxy' in k.lower()}
        with contextlib.redirect_stdout(out): exec(cells[1],gl)
        os.environ.update(old);ck('notebook chat loop works',out.getvalue().count('n=2')==2 and 'n=4' in out.getvalue(),out.getvalue())
    finally: os_.shutdown()
    ck('one-tap Colab link',g.locator('#cb [data-web="https://huggingface.co/nice/Tiny-GGUF/colab"]').count()==1);g.click('[data-cb=x]')
    g.click('[data-online]');time.sleep(2.5);x=say('hi');ck('one tap runs a Hugging Face model online, free','cloud big/One:free' in x,x)
    g.click('nav >> text=Library');g.evaluate('scrollTo(0,0)');g.click('[data-r=auto]');time.sleep(2);g.locator('#route').scroll_into_view_if_needed();g.screenshot(path=d+'/7.png');g.click('nav >> text=Chat');g.click('[data-m=fast]');x=say('hi');ck('automatic: online when available','cloud' in x,x)
    g.check('#privc');n=len(PAID);x=say('secret');ck('On device keeps a chat private',x.startswith('ok') and len(PAID)==n,x);g.uncheck('#privc')
    CH['limit']=1;x=say('hi');ck('limit reached: offline model answers','ok' in x and 'cloud' not in x,x);n=len(PAID);x=say('hi');ck('then stays offline for a minute',len(PAID)==n and 'ok' in x,x);CH.pop('limit')
    k=st()['apiKey'];n=len(PAID);q0=urllib.request.Request('http://127.0.0.1:7842/v1/chat/completions',data=b'{"messages":[{"role":"user","content":"x"}]}',headers={'Authorization':'Bearer '+k});api('/api/do/route',{'ID':'auto'});urllib.request.build_opener(urllib.request.ProxyHandler({})).open(q0,timeout=20).read();ck('other programs stay on device',len(PAID)==n)
    api('/api/do/route',{'ID':'offline'});time.sleep(2);n=len(PAID);x=api('/api/chat',{'messages':[{'role':'user','content':'x'}],'online':True});ck('offline only sends nothing out',len(PAID)==n and 'ok' in x,x)
    api('/api/do/context',{'Num':4096});ck('chat memory setting applies',wait(lambda:st()['context']==4096 and st()['self']['engine']=='ready'))
    g.click('nav >> text=Library');g.click('[data-l=sites]');time.sleep(.5);g.fill('#wu','example.com');g.click('#wadd');time.sleep(2);ck('website added',g.locator('#wlist >> text=https://example.com').count()==1);ck('no sideways scroll',not g.evaluate('document.documentElement.scrollWidth>innerWidth'));ck('no page errors',not er,er)
finally:p0.stdin.close()
print(ok,'passed',bad,'failed');print(d)
