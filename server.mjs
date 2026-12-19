import {spawn,execFileSync} from 'node:child_process'
import {mkdtempSync,readFileSync,writeFileSync} from 'node:fs'
import {tmpdir} from 'node:os'
import {resolve} from 'node:path'
import {DatabaseSync} from 'node:sqlite'
import http from 'node:http'
import net from 'node:net'
import {setTimeout as delay} from 'node:timers/promises'
import {WebSocketServer,createWebSocketStream} from 'ws'

const seed=resolve('paint.bundle')
const work=mkdtempSync(tmpdir()+'/crease-paint-')
process.chdir(work)
process.env.CREASE_HOME=work+'/identity'
delete process.env.CREASE_KEY
delete process.env.CREASE_KNOWN_HOSTS
const run=(cmd,...args)=>execFileSync(cmd,args,{encoding:'utf8',stdio:['ignore','pipe','pipe']})
const crease=(...args)=>run('crease',...args)
const sshPort=Number(process.env.LOCAL_SSH_PORT || 23022)
const repo='ssh://127.0.0.1:'+sshPort+'/paint'
crease('key','init')
const child=spawn('crease',['serve','--listen','127.0.0.1:'+sshPort,'--data','data','--owner-key','identity/id_ed25519.pub'],{stdio:'inherit'})
child.on('exit',code=>process.exit(code??1))
process.on('exit',()=>child.kill())
for(const sig of ['SIGINT','SIGTERM']) process.on(sig,()=>child.kill())
for(let i=0;i<100;i++){
  try {run('ssh-keygen','-y','-f','data/host_key');break} catch {await delay(50)}
}
const pub=run('ssh-keygen','-y','-f','data/host_key').trim().split(' ').slice(0,2).join(' ')
writeFileSync('identity/known_hosts','[127.0.0.1]:'+sshPort+' '+pub+'\n')
run('git','clone','-q','-b','main',seed,'source')
crease('init','-b','bootstrap','seed')
crease('-C','seed','git','import','../source','--ref','main','-b','main')
crease('-C','seed','switch','main')
crease('-C','seed','create',repo,'.')
crease('-C','seed','push')
if(process.env.DEMO_PUBLIC_KEY) {
  writeFileSync('developer.pub',process.env.DEMO_PUBLIC_KEY.trim()+'\n')
  crease('-C','seed','access','grant','../developer.pub','--role','admin')
}
crease('clone',repo,'site')
// A successful SSH push can precede the WebSocket closing. Check the
// committed ref on each public read instead of guessing when a push finished.
// All data still comes from an authenticated, fast-forward-only clone.
const db=new DatabaseSync('data/server.db',{readOnly:true})
const main=db.prepare(`
  SELECT refs.head FROM refs JOIN repositories ON repositories.id = refs.repo
  WHERE repositories.name = 'paint' AND refs.name = 'main'
`)
const files={'/':'index.html','/index.html':'index.html','/paint.js':'paint.js','/style.css':'style.css','/artwork.js':'artwork.js'}
function snapshot(){
  const history=crease('-C','site','log','--full-history','--json','-n','50')
  const head=JSON.parse(history).commits[0].id
  const assets=new Map()
  for(const file of new Set(Object.values(files)))assets.set(file,readFileSync('site/'+file))
  console.log('Serving paint at',head)
  return {head,history,assets}
}
let published=snapshot()
function current(){
  if(main.get().head!==published.head){
    crease('-C','site','pull','--ff-only')
    // Swap history and assets together, only after every file is ready.
    published=snapshot()
  }
  return published
}
const service=http.createServer((req,res)=>{
  const path=req.url.split('?')[0]
  res.setHeader('Cache-Control','no-store')
  res.setHeader('X-Content-Type-Options','nosniff')
  res.setHeader('Content-Security-Policy',"default-src 'self'; img-src 'self' blob: data:; style-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
  if(path==='/healthz')return res.end('ok')
  if(path==='/host-key')return res.end(pub+'\n')
  if(path!=='/history.json'&&!Object.hasOwn(files,path))return res.writeHead(404).end()
  try{
    const {head,history,assets}=current()
    res.setHeader('X-Crease-Revision',head)
    if(path==='/history.json'){res.setHeader('Content-Type','application/json');return res.end(history)}
    const file=files[path]
    res.setHeader('Content-Type',({'js':'text/javascript','html':'text/html','css':'text/css'})[file.split('.')[1]]+'; charset=utf-8')
    return res.end(assets.get(file))
  }catch(err){
    console.error('Could not publish the current revision:',err.message)
    res.writeHead(503,{'Retry-After':'1'}).end('Current revision unavailable')
  }
})
const wss=new WebSocketServer({noServer:true,maxPayload:1024*1024})
service.on('upgrade',(req,socket,head)=>{
  if(req.url!=='/crease'||req.headers.origin||wss.clients.size>=12||!process.env.DEMO_PUBLIC_KEY)return socket.destroy()
  wss.handleUpgrade(req,socket,head,ws=>{
    const pipe=createWebSocketStream(ws), tcp=net.connect(sshPort,'127.0.0.1')
    tcp.on('error',()=>pipe.destroy())
    pipe.on('error',()=>tcp.destroy())
    pipe.on('close',()=>tcp.destroy())
    tcp.pipe(pipe).pipe(tcp)
  })
})
service.listen(Number(process.env.PORT||10000),process.env.BIND||'0.0.0.0')
