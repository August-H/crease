import net from 'node:net'
import {WebSocket,createWebSocketStream} from 'ws'
import {writeFileSync} from 'node:fs'
const url=new URL(process.argv[2])
if(url.protocol!=='https:' && !(url.protocol==='http:'&&url.hostname==='127.0.0.1'))throw Error('Use HTTPS or loopback')
const response=await fetch(new URL('/host-key',url),{redirect:'error'})
const key=(await response.text()).trim()
if(!response.ok||!/^ssh-ed25519 [a-zA-Z0-9+/=]+$/.test(key))throw Error('Invalid host key')
const port=Number(process.env.TUNNEL_PORT||23222)
const hosts=process.env.CREASE_KNOWN_HOSTS||'demo_known_hosts'
writeFileSync(hosts,'[127.0.0.1]:'+port+' '+key+'\n',{mode:0o600})
url.protocol=url.protocol==='https:'?'wss:':'ws:'
url.pathname='/crease'
net.createServer(tcp=>{
  const ws=new WebSocket(url,{perMessageDeflate:false,handshakeTimeout:20000})
  const stream=createWebSocketStream(ws)
  stream.on('error',err=>{console.error(err.message);tcp.destroy()})
  tcp.on('error',()=>stream.destroy())
  tcp.on('close',()=>stream.destroy())
  stream.pipe(tcp).pipe(stream)
}).listen(port,'127.0.0.1',()=>console.log('ssh://127.0.0.1:'+port+'/paint via '+url.host))
