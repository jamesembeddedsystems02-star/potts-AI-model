import subprocess,os,time,json
from playwright.sync_api import sync_playwright
H=os.path.dirname(os.path.abspath(__file__));os.chdir(H);d=H+'/run/c%d'%time.time();os.makedirs(d+'/models');os.link(H+'/small.gguf',d+'/models/small.gguf')
p0=subprocess.Popen(['./potts','-data',d,'-engine',H+'/fake_engine','-ui','127.0.0.1:7831','-headless','-token','tok','-stdin-guard','-platform','windows'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=open('p.log','w'),env=dict(os.environ,HTTPS_PROXY='http://127.0.0.1:1'));p0.stdout.readline()
ok=bad=0
def ck(n,c,x=''):
    global ok,bad;ok+=bool(c);bad+=not c;print('PASS' if c else 'FAIL',n,'' if c else x,flush=True)
try:
  with sync_playwright() as p:
    b=p.chromium.launch();c=b.new_context(viewport={'width':390,'height':800},device_scale_factor=1.5,has_touch=True,is_mobile=True);g=c.new_page();er=[];g.on('pageerror',lambda e:er.append(str(e)));g.goto('http://127.0.0.1:7831/?k=tok');time.sleep(3)
    g.click('[data-m=code]');time.sleep(2);g.screenshot(path='1.png')
    def go(q):
        g.click('#clear');g.fill('#q',q);g.click('#send');time.sleep(.3);[time.sleep(.2) for _ in range(300) if g.evaluate("!!busy")];return g.evaluate("({c:msgs[1].content,k:msgs[1].chk,b:msgs[1].bad,e:msgs[1].err})")
    r=go('counter app');ck('broken page is found and fixed',r['k'].startswith('Tested: ran without errors, after 1 fix'),r);g.screenshot(path='2.png')
    g.click('[data-run]');time.sleep(1.5);f=g.frame_locator('#vf');f.locator('#b').click();f.locator('#b').click();ck('preview runs and responds',f.locator('#o').inner_text()=='2');g.screenshot(path='3.png');g.click('#vx')
    r=go('loop app');ck('endless loop caught, app stays alive','after 1 fix' in r['k'],r)
    r=go('cdn app');ck('internet dependency caught','after 1 fix' in r['k'],r)
    r=go('hostile app');g.click('[data-run]');time.sleep(1.5);t=g.frame_locator('#vf').locator('#o').inner_text();ck('hostile page is sealed in',t=='parent blocked,cookie blocked fetch blocked',t);g.click('#vx')
    r=go('split app');ck('three files checked',r['k'].startswith('Tested: ran without errors.'),r);g.click('[data-run]');time.sleep(1.2);l=g.frame_locator('#vf').locator('#o');ck('html, css and js joined',l.inner_text()=='joined' and l.evaluate('e=>getComputedStyle(e).color')=='rgb(1, 2, 3)');g.click('#vx')
    r=go('python script');ck('python syntax error fixed',r['k'].startswith('Tested: syntax is correct, after 1 fix'),r)
    r=go('long script');ck('cut-off program completed',r['k'].startswith('Tested: syntax is correct.') and 'def add(a,b):\n    return a+b\nprint' in r['c'],r);ck('file name kept',g.locator('.cb .h span').first.inner_text()=='add.py')
    with g.expect_download() as dl:g.click('[data-save]')
    ck('save gives the file',dl.value.suggested_filename=='add.py' and 'return a+b' in open(dl.value.path()).read())
    r=go('never works');ck('gives up honestly after 2 fixes',r['b'] and 'Still has an error' in r['k'],r)
    g.evaluate("""()=>{window.G=['for(let i=0;i<3;i++){x+=i}','while(a[")"]){b()}','const s="for (x) {";','do{q()}while(z)','for(const k of m)n++','/* while(1){} */','obj.for({})',"let t=`while(${1}){`"].map(c=>{try{new Function(guard(c).replace(/await/g,''));return guard(c)}catch(e){return 'BAD '+c+' '+e}})}""") if False else None
    print(g.evaluate("""['for(let i=0;i<3;i++){x+=i}','while(a[")"]){b()}','const s="for (x) {";','do{q()}while(z)','for(const k of m)n++','/* while(1){} */','obj.for({})'].map(guard)"""))
    g.click('[data-m=fast]');r=go('hi');ck('normal chat unchanged',r['c'].startswith('ok') and not r['k'],r)
    ck('no page errors',not [e for e in er if not any(x in e for x in('button is','A loop','oops'))],er)
finally:p0.stdin.close()
print(ok,'passed',bad,'failed')
