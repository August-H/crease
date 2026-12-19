'use strict'
const $=id=>document.getElementById(id), icon=id=>'<svg aria-hidden="true" class="icon"><use href="#i-'+id+'"/></svg>'
document.querySelectorAll('[data-icon]').forEach(n=>n.insertAdjacentHTML('afterbegin',icon(n.dataset.icon)))
function btn(id,title,click,label=''){
  const b=document.createElement('button')
  b.title=title;b.setAttribute('aria-label',title);b.innerHTML=id?icon(id):'';b.append(label);b.onclick=click
  return b
}
function canvas(w=W,h=H){const a=document.createElement('canvas');a.width=w;a.height=h;return a}
function copy(a){const b=canvas(a.width,a.height);b.getContext('2d').drawImage(a,0,0);return b}
const stage=$('stage'),image=$('image'),sheet=$('sheet'),form=$('form'),dialog=form.parentNode
let W=1200,H=840,layers=[],at=0,undo=[],step=-1,saved,docName='Alpine Lake',tool='Brush',size=18,opacity=100,filled=false,tolerance=16
let selection=null,clip=null,drag,scale=1,ox=0,oy=0,space=false,toastTimer
function toast(msg){$('toast').hidden=false;$('toast').textContent=msg;clearTimeout(toastTimer);toastTimer=setTimeout(()=>$('toast').hidden=true,2700)}
function ask(title,fields,action,confirm='OK'){
  document.querySelector('h2').textContent=title
  $('fields').innerHTML=fields;$('confirm').textContent=confirm;$('cancel').hidden=!action
  $('cancel').onclick=()=>dialog.close()
  form.onsubmit=e=>{e.preventDefault();const data=Object.fromEntries(new FormData(form));dialog.close();action?.(data)}
  dialog.showModal();form.querySelector('input')?.select()
}
function make(name){
  const l={name,bitmap:canvas(),alpha:1,mode:'source-over',visible:true}
  layers.splice(++at,0,l);at=layers.indexOf(l)
  return l.bitmap.getContext('2d')
}
function composite(ctx,list=layers){
  ctx.clearRect(0,0,W,H);ctx.save()
  for(const l of list)if(l.visible){ctx.globalAlpha=l.alpha;ctx.globalCompositeOperation=l.mode;ctx.drawImage(l.bitmap,0,0)}
  ctx.restore()
}
function render(){
  if(image.width!==W||image.height!==H){image.width=W;image.height=H}
  composite(image.getContext('2d'))
  $('selection').style.display=selection?'block':'none'
  if(selection){
    const {x,y,w,h}=selection
    Object.assign($('selection').style,{left:x*scale+'px',top:y*scale+'px',width:w*scale+'px',height:h*scale+'px'})
  }
}
const snapshot=()=>layers.map(l=>({...l}))
function record(label,symbol='layers'){
  undo.splice(step+1);undo.push({label,symbol,W,H,at,layers:snapshot()})
  const retained=new Set()
  let pixels=0
  for(let i=undo.length-1;i>=0;i--){
    for(const l of undo[i].layers)if(!retained.has(l.bitmap)){retained.add(l.bitmap);pixels+=l.bitmap.width*l.bitmap.height}
    if(i<undo.length-2&&(pixels>48000000||undo.length-i>50)){undo.splice(0,i+1);break}
  }
  step=undo.length-1;drawUI();$('history').scrollTop=$('history').scrollHeight
}
function go(i){
  if(!undo[i]||drag)return
  const a=undo[step=i],resize=W!==a.W||H!==a.H
  W=a.W;H=a.H;at=a.at;layers=a.layers.map(l=>({...l}));selection=null
  drawUI();if(resize)fit()
}
function drawUI(){
  render()
  $('name').textContent=docName;$('dirty').textContent=saved===undo[step]?'':'•'
  document.title=docName+' · Pigment'
  $('dimensions').innerHTML=icon('scan')+W+' × '+H+' px'
  $('layers').replaceChildren()
  layers.forEach((l,i)=>{
    const row=document.createElement('div'),name=document.createElement('span')
    row.className='layer'+(i===at?' active':'')
    name.textContent=l.name;row.title=l.name+' · Double-click to rename'
    const visibility=btn(l.visible?'eye':'eye-off',(l.visible?'Hide ':'Show ')+l.name,e=>{
      e.stopPropagation();l.visible=!l.visible;record(l.visible?'Show layer':'Hide layer','eye')
    })
    const thumb=canvas(88,64),z=Math.min(88/W,64/H)
    thumb.className='thumb';thumb.getContext('2d').drawImage(l.bitmap,(88-W*z)/2,(64-H*z)/2,W*z,H*z)
    row.append(visibility,thumb,name)
    row.onclick=()=>{if(at!==i){at=i;drawUI()}}
    row.ondblclick=rename
    $('layers').prepend(row)
  })
  $('mode').value=layers[at].mode;$('alpha').value=Math.round(layers[at].alpha*100)
  $('up').disabled=at===layers.length-1;$('down').disabled=$('merge').disabled=at===0
  $('remove').disabled=layers.length===1
  $('undo').disabled=step<=0;$('redo').disabled=step+1===undo.length
  $('history').replaceChildren(...undo.map((s,i)=>{
    const b=btn(s.symbol,s.label,()=>go(i),s.label)
    b.className=i===step?'active':i>step?'future':''
    return b
  }))
}
function rename(){
  ask('Rename layer','<label>Name <input name="name" required maxlength="60"></label>',v=>{layers[at].name=v.name;record('Rename layer')},'Rename')
  form.elements.name.value=layers[at].name;form.elements.name.select()
}
function canAdd(){
  try{check(W,H,layers.length+1);return true}catch(e){toast(e.message);return false}
}
async function importLayer(){
  if(!canAdd())return
  const input=document.createElement('input');input.type='file';input.accept='image/*'
  input.onchange=async()=>{
    const f=input.files[0];if(!f)return
    try{
      const a=await createImageBitmap(f)
      if(!canAdd()){a.close();return}
      const z=Math.min(1,W/a.width,H/a.height),w=Math.round(a.width*z),h=Math.round(a.height*z)
      make(f.name).drawImage(a,Math.floor((W-w)/2),Math.floor((H-h)/2),w,h)
      a.close();selection=null;record('Import layer','image');choose('Move')
    }catch{toast('Could not import that image.')}
  }
  input.click()
}
function add(){if(!canAdd())return;make('Layer '+(layers.length+1));record('New layer','plus');$('layers').firstChild.scrollIntoView({block:'nearest'})}
$('add').onclick=add
$('remove').onclick=()=>{if(layers.length>1){layers.splice(at,1);at=Math.max(0,at-1);record('Delete layer','trash-2')}}
$('duplicate').onclick=()=>{if(!canAdd())return;const l=layers[at];layers.splice(++at,0,{...l,name:l.name+' copy'});record('Duplicate layer','copy')}
$('merge').onclick=()=>{if(!at)return;const a=canvas();composite(a.getContext('2d'),layers.slice(at-1,at+1));layers.splice(at-1,2,{bitmap:a,name:layers[at-1].name,visible:true,alpha:1,mode:'source-over'});at--;record('Merge down')}
for(const [id,delta] of [['up',1],['down',-1]])$(id).onclick=()=>{const n=at+delta;if(layers[n]){[layers[n],layers[at]]=[layers[at],layers[n]];at=n;record('Reorder layers')}}
$('alpha').onchange=e=>{layers[at].alpha=Math.min(100,Math.max(0,+e.target.value))/100;record('Layer opacity')}
$('mode').onchange=e=>{layers[at].mode=e.target.value;record('Blending mode','blend')}
$('undo').onclick=()=>go(step-1);$('redo').onclick=()=>go(step+1)
function start(name,label){
  docName=name;selection=null;undo=[];step=-1;record(label,'image');saved=undo[step];drawUI();fit()
}
function sample(){
  W=1200;H=840;layers=[];at=-1;alpine(make);start('Alpine Lake','Open sample')
}
function guard(fn){
  if(saved!==undo[step])ask('Replace current image?','Unsaved changes will be lost. Save a layered project first if you want to keep editing it.',fn,'Replace')
  else fn()
}
const dims=()=>'<label>Width (px)<input type="number" name="w" min="1" max="8192" required value="'+W+'"></label><label>Height (px)<input type="number" name="h" min="1" max="8192" required value="'+H+'"></label>'
function check(w,h,n=1){if(!Number.isInteger(w)||!Number.isInteger(h)||w<1||h<1||Math.max(w,h)>8192||w*h>16000000||w*h*n>64000000||n<1||n>64)throw Error('Limit: 8192 px per side, 16 MP per image, 64 MP across up to 64 layers.')}
function newDoc(){guard(()=>ask('New image',dims()+'<label>Background<select name="bg"><option>White</option><option>Transparent</option></select></label>',v=>{
  try{check(+v.w,+v.h)}catch(e){return toast(e.message)}
  W=+v.w;H=+v.h;layers=[];at=-1;const c=make('Background')
  if(v.bg==='White'){c.fillStyle='white';c.fillRect(0,0,W,H)}
  start('Untitled','New image')
},'Create'))}
function transform(label,w,h,draw){
  try{check(w,h,layers.length)}catch(e){return toast(e.message)}
  for(const l of layers){
    const a=canvas(w,h);draw(a.getContext('2d'),l.bitmap);l.bitmap=a
  }
  W=w;H=h;selection=null;record(label,'scaling');fit()
}
function resize(){
  ask('Resize image',dims()+'<label>Keep aspect ratio<input type="checkbox" name="ratio" checked></label>',v=>transform('Resize image',+v.w,+v.h,(c,a)=>c.drawImage(a,0,0,+v.w,+v.h)),'Resize')
  const {w,h,ratio}=form.elements
  w.oninput=()=>{if(ratio.checked)h.value=Math.max(1,Math.round(+w.value*H/W))}
  h.oninput=()=>{if(ratio.checked)w.value=Math.max(1,Math.round(+h.value*W/H))}
  ratio.onchange=w.oninput
}
function crop(){
  if(!selection)return choose('Crop')
  const {x,y,w,h}=selection;transform('Crop',w,h,(c,a)=>c.drawImage(a,-x,-y));choose('Select')
}
function autoLevel(){
  const {x,y,w,h}=area(),a=copy(layers[at].bitmap),c=a.getContext('2d'),pixels=c.getImageData(x,y,w,h)
  const v=pixels.data,hist=new Uint32Array(256)
  let count=0
  for(let i=0;i<v.length;i+=4)if(v[i+3]){
    const lum=Math.round(.2126*v[i]+.7152*v[i+1]+.0722*v[i+2]);hist[lum]++;count++
  }
  if(!count)return toast('No visible pixels in this area')
  let lo=0,hi=255,left=0,right=0
  while(lo<255&&(left+hist[lo])<=count*.005)left+=hist[lo++]
  while(hi>0&&(right+hist[hi])<=count*.005)right+=hist[hi--]
  if(hi<=lo)return toast('No tonal range to adjust')
  for(let i=0;i<v.length;i+=4)for(let j=0;j<3;j++)v[i+j]=(v[i+j]-lo)*255/(hi-lo)
  c.putImageData(pixels,x,y);layers[at].bitmap=a;record('Auto levels','sun-medium')
}
function invert(){
  const {x,y,w,h}=area(),a=copy(layers[at].bitmap),c=a.getContext('2d'),pixels=c.getImageData(x,y,w,h)
  for(let i=0;i<pixels.data.length;i+=4)for(let j=0;j<3;j++)pixels.data[i+j]=255-pixels.data[i+j]
  c.putImageData(pixels,x,y);layers[at].bitmap=a;record('Invert colors','wand-sparkles')
}
function effect(label,filter){
  const c=canvas().getContext('2d');limit(c);c.filter=filter;c.drawImage(layers[at].bitmap,0,0)
  const result=copy(layers[at].bitmap),out=result.getContext('2d');limit(out);out.clearRect(0,0,W,H);out.drawImage(c.canvas,0,0)
  layers[at].bitmap=result;record(label,'wand-sparkles')
}
function adjust(name,fn,min,max,value){
  ask(name,'<label>Amount<input type="range" name="amount" min="'+min+'" max="'+max+'" value="'+value+'"></label>',v=>effect(name,fn(v.amount)),'Apply')
}
function download(blob,file){
  const a=document.createElement('a');a.href=URL.createObjectURL(blob);a.download=file;a.click();setTimeout(()=>URL.revokeObjectURL(a.href),15000)
}
function save(){
  const data={format:'pigment-1',W,H,at,layers:layers.map(l=>({...l,bitmap:l.bitmap.toDataURL()}))}
  download(new Blob([JSON.stringify(data)],{type:'application/json'}),docName+'.pigment');saved=undo[step];drawUI()
}
function exportImage(){
  ask('Export image','<label>File name <input name="filename" required></label><label>Format<select name="type"><option>PNG</option><option>JPEG</option><option>WebP</option></select></label><p>'+W+' × '+H+' pixels · Visible layers combined</p>',v=>{
    const out=canvas(),c=out.getContext('2d')
    if(v.type==='JPEG'){c.fillStyle='white';c.fillRect(0,0,W,H)}
    c.drawImage(image,0,0);out.toBlob(blob=>download(blob,v.filename+'.'+v.type.toLowerCase()),'image/'+v.type.toLowerCase(),.95)
  },'Export')
  form.elements.filename.value=docName
}
$('export').onclick=exportImage
function openFile(){guard(()=>{$('file').value='';$('file').click()})}
async function loadFile(f){
  if(!f)return
  try{
    const name=f.name.replace(/\.[^.]+$/,'')
    if(f.name.endsWith('.pigment')){
      const data=JSON.parse(await f.text())
      if(data.format!=='pigment-1'||!Number.isInteger(data.at)||!data.layers[data.at])throw Error()
      check(data.W,data.H,data.layers.length)
      const next=[]
      for(const l of data.layers){
        if(!l.bitmap.startsWith('data:image/png;base64,')||typeof l.name!=='string'||typeof l.visible!=='boolean'||!Number.isFinite(l.alpha)||l.alpha<0||l.alpha>1||![...$('mode').options].some(o=>o.value===l.mode))throw Error()
        const a=new Image();a.src=l.bitmap;await a.decode()
        if(a.width!==data.W||a.height!==data.H)throw Error()
        next.push({...l,bitmap:copy(a)})
      }
      W=data.W;H=data.H;layers=next;at=data.at
    }else{
      const a=await createImageBitmap(f);check(a.width,a.height);W=a.width;H=a.height;layers=[];at=-1;make('Background').drawImage(a,0,0);a.close()
    }
    start(name,'Open image')
  }catch(e){toast(e.message.startsWith('Limit')?e.message:'Could not open this image or project.')}
}
$('file').onchange=e=>loadFile(e.target.files[0])
stage.ondragover=e=>e.preventDefault()
stage.ondrop=e=>{e.preventDefault();const f=e.dataTransfer.files[0];guard(()=>loadFile(f))}
function limit(c){if(selection){const {x,y,w,h}=selection;c.beginPath();c.rect(x,y,w,h);c.clip()}}
function area(){return selection||{x:0,y:0,w:W,h:H}}
function clearArea(){
  const {x,y,w,h}=area(),a=copy(layers[at].bitmap);a.getContext('2d').clearRect(x,y,w,h);layers[at].bitmap=a;record('Erase selection','eraser')
}
function copyArea(cut=false){
  const {x,y,w,h}=area();clip={x,y,a:canvas(w,h)};clip.a.getContext('2d').drawImage(layers[at].bitmap,-x,-y)
  if(cut)clearArea();else toast('Copied to Pigment clipboard')
}
function paste(){
  if(!canAdd())return
  if(!clip)return toast('Copy pixels first')
  const {a,x,y}=clip;make('Pasted pixels').drawImage(a,x<W?x:0,y<H?y:0);selection=null;record('Paste','copy');choose('Move')
}
window.addEventListener('paste',async e=>{
  if(dialog.open||!e.clipboardData.files.length)return
  try{const a=await createImageBitmap(e.clipboardData.files[0]);clip={a,x:0,y:0};paste()}catch{toast('Could not paste image')}
})
let hue=218,sat=.86,val=.93
const front=$('front'),back=$('back'),spectrum=$('spectrum')
function hex(rgb){return '#'+Array.from(rgb).slice(0,3).map(n=>Math.round(n).toString(16).padStart(2,'0')).join('')}
function updateColor(str){
  const values=str.slice(1).match(/../g).map(x=>parseInt(x,16))
  front.value=str;$('hex').value=str;$('code').firstChild.style.background=str;$('rgb').textContent='RGB  '+values.join(', ')
  spectrum.style.backgroundColor='hsl('+hue+' 100% 50%)';$('hue').value=hue
  Object.assign(spectrum.firstChild.style,{left:sat*100+'%',top:(1-val)*100+'%'})
}
function setColor(str){
  const [r,g,b]=str.slice(1).match(/../g).map(x=>parseInt(x,16)/255),m=Math.min(r,g,b)
  val=Math.max(r,g,b);const d=val-m;sat=val?d/val:0
  if(d)hue=(360+60*(val===r?(g-b)/d:val===g?2+(b-r)/d:4+(r-g)/d))%360
  updateColor(str)
}
function mix(){
  updateColor(hex([5,3,1].map(n=>{const k=(n+hue/60)%6;return 255*val*(1-sat*Math.max(0,Math.min(k,4-k,1)))})))
}
const clamp=(n,max)=>Math.max(0,Math.min(max,n))
spectrum.onpointerdown=e=>{spectrum.setPointerCapture(e.pointerId);spectrum.onpointermove(e)}
spectrum.onpointermove=e=>{
  if(!e.buttons)return
  const r=spectrum.getBoundingClientRect();sat=clamp((e.clientX-r.left)/r.width,1);val=1-clamp((e.clientY-r.top)/r.height,1);mix()
}
$('hue').oninput=e=>{hue=+e.target.value;mix()}
front.oninput=()=>setColor(front.value)
$('hex').onchange=e=>{let v=e.target.value.replace('#','');setColor(/^[a-f0-9]{6}$/i.test(v)?'#'+v:front.value)}
$('swap').onclick=()=>{const f=front.value;setColor(back.value);back.value=f}
$('reset').onclick=()=>{setColor('#000000');back.value='#ffffff'}
for(const v of '101820 4e586a 939caa d0d5dd ffffff ff5146 ff8f2e ffc834 79c348 12b687 0a5760 18b8cc 58b7fa 2366ed 4941c9 8e55e8 d154c4 fb78a6 a3674e f1c493'.split(' ')){
  const b=btn('','#'+v,()=>setColor('#'+v));b.style.background='#'+v;b.oncontextmenu=e=>{e.preventDefault();back.value='#'+v};$('swatches').append(b)
}
setColor('#2366ed');back.value='#ffffff'
const items=[
 ['Select','square-dashed','S'],['Move','move','V'],['Crop','crop','C'],null,
 ['Brush','paintbrush','B'],['Pencil','pencil','P'],['Eraser','eraser','E'],['Fill','paint-bucket','F'],['Gradient','blend','G'],['Picker','pipette','I'],null,
 ['Text','type','T'],['Line','minus','L'],['Rectangle','rectangle-horizontal','R'],['Ellipse','circle','O'],null,
 ['Hand','hand','H'],['Zoom','zoom-in','Z']
]
const symbols={},keys={}
for(const t of items){
  if(!t){$('tools').append(document.createElement('hr'));continue}
  const [name,id,k]=t;symbols[name]=id;keys[k.toLowerCase()]=name
  const b=btn(id,name+' ('+k+')',()=>choose(name));b.id='tool'+name;$('tools').append(b)
}
const isStroke=()=>['Brush','Pencil','Eraser'].includes(tool)
const shape=()=>['Rectangle','Ellipse'].includes(tool)
function choose(next){
  if(drag)return
  tool=next;for(const k in symbols)$('tool'+k).classList.toggle('active',k===tool)
  $('current').innerHTML=icon(symbols[tool])+tool
  $('cursor').style.display='none'
  const opts=$('options');opts.replaceChildren()
  function number(label,value,min,max,change,unit){
    const group=document.createElement('label')
    group.innerHTML=label+' <input type="range"><input type="number">'+unit
    for(const input of group.querySelectorAll('input')){
      input.min=min;input.max=max;input.value=value;input.setAttribute('aria-label',label+(input.type==='range'?' slider':''))
      input[input.type==='range'?'oninput':'onchange']=()=>{
        const v=Math.max(min,Math.min(max,Math.round(+input.value)))
        group.querySelectorAll('input').forEach(n=>n.value=v);change(v)
      }
    }
    opts.append(group)
  }
  if(isStroke()||shape()||tool==='Line'||tool==='Text')number(tool==='Text'?'Font size':'Size',size,1,240,v=>size=v,'px')
  if(tool==='Fill')number('Tolerance',tolerance,0,255,v=>tolerance=v,'')
  if(isStroke()||shape()||['Line','Fill','Gradient','Text'].includes(tool))number('Opacity',opacity,1,100,v=>opacity=v,'%')
  if(shape()){
    const b=document.createElement('select')
    b.innerHTML='<option>Outline</option><option>Filled</option>';b.selectedIndex=+filled;b.onchange=()=>filled=!!b.selectedIndex;opts.append(b)
  }
  if(tool==='Crop')opts.append(btn('crop','Crop selection',crop,'Apply crop'))
  if(tool==='Select')opts.append(btn('x','Deselect',deselect,'Deselect'))
  const hint={Hand:'Drag to pan',Move:'Drag the active layer or selected pixels',Picker:'Click to sample the visible color',Gradient:'Drag from primary to secondary color',Zoom:'Click to zoom in · Right-click to zoom out'}
  if(hint[tool])opts.append(hint[tool])
  image.style.cursor=tool==='Hand'?'grab':tool==='Move'?'move':tool==='Zoom'?'zoom-in':tool==='Text'?'text':isStroke()?'none':'crosshair'
}
$('pick').onclick=()=>choose('Picker')
function view(){
  Object.assign(sheet.style,{left:ox+'px',top:oy+'px',width:W*scale+'px',height:H*scale+'px'})
  $('percent').textContent=Math.round(scale*100)+'%';$('zoom').value=100*Math.log(scale/.02)/Math.log(1600)
  image.style.imageRendering=scale>3?'pixelated':'auto';render()
}
function fit(){
  scale=Math.max(.01,Math.min((stage.clientWidth-56)/W,(stage.clientHeight-96)/H,4))
  ox=(stage.clientWidth-W*scale)/2;oy=(stage.clientHeight-H*scale)/2+7;view()
}
function zoom(z,x=stage.clientWidth/2,y=stage.clientHeight/2){
  z=Math.max(.02,Math.min(32,z));ox=x-(x-ox)*z/scale;oy=y-(y-oy)*z/scale;scale=z;view()
}
$('plus').onclick=()=>zoom(scale*1.25);$('minus').onclick=()=>zoom(scale/1.25);$('fit').onclick=fit;$('percent').onclick=()=>zoom(1)
$('zoom').oninput=e=>zoom(.02*1600**(+e.target.value/100))
stage.onwheel=e=>{e.preventDefault();const r=stage.getBoundingClientRect();zoom(scale*Math.exp(-e.deltaY*.002),e.clientX-r.left,e.clientY-r.top)}
new ResizeObserver(fit).observe(stage)
function deselect(){selection=null;render()}
function pos(e){
  const r=stage.getBoundingClientRect(),u=e.clientX-r.left,v=e.clientY-r.top
  return {u,v,x:Math.floor((u-ox)/scale),y:Math.floor((v-oy)/scale)}
}
function fill(a,p,color){
  const ctx=a.getContext('2d'),{x,y,w,h}=area()
  if(p.x<x||p.x>=x+w||p.y<y||p.y>=y+h)return
  const data=ctx.getImageData(x,y,w,h).data,idx=(p.y-y)*w+p.x-x,base=data.slice(idx*4,idx*4+4)
  const visited=new Uint8Array(w*h),q=new Int32Array(w*h)
  let head=0,tail=0
  function addPixel(i){
    if(visited[i])return
    visited[i]=1
    for(let k=0;k<4;k++)if(Math.abs(data[i*4+k]-base[k])>tolerance)return
    q[tail++]=i
  }
  addPixel(idx)
  const mask=ctx.createImageData(w,h),rgb=color.slice(1).match(/../g).map(v=>parseInt(v,16))
  while(head<tail){
    const i=q[head++];for(let k=0;k<3;k++)mask.data[i*4+k]=rgb[k];mask.data[i*4+3]=255
    if(i%w)addPixel(i-1);if(i%w<w-1)addPixel(i+1);if(i>=w)addPixel(i-w);if(i<w*(h-1))addPixel(i+w)
  }
  const tmp=canvas(w,h);tmp.getContext('2d').putImageData(mask,0,0);ctx.globalAlpha=opacity/100;ctx.drawImage(tmp,x,y)
}
stage.oncontextmenu=e=>e.preventDefault()
stage.onpointerdown=e=>{
  if(drag||e.button>2)return
  closeMenu()
  const p=pos(e),{x,y}=p,l=layers[at],right=e.button===2,color=right?back.value:front.value
  const pan=space||tool==='Hand'||e.button===1
  if(document.activeElement.matches('input,select'))document.activeElement.blur()
  if(!pan&&(x<0||x>=W||y<0||y>=H))return
  if(!pan&&tool==='Zoom')return zoom(scale*(right?.8:1.25),p.u,p.v)
  if(!pan&&tool==='Picker'){
    const rgb=image.getContext('2d').getImageData(x,y,1,1).data
    if(right)back.value=hex(rgb);else setColor(hex(rgb));return
  }
  const selecting=['Select','Crop'].includes(tool)
  if(!pan&&!selecting&&!l.visible)return toast('Show the active layer before drawing')
  if(!pan&&tool==='Text')return ask('Add text','<label>Text<input name="text" required autofocus></label><label>Typeface<select name="font"><option>Arial</option><option>Georgia</option><option>Courier New</option></select></label>',v=>{
    l.bitmap=copy(l.bitmap);const c=l.bitmap.getContext('2d');limit(c);c.globalAlpha=opacity/100;c.font=size+'px '+v.font;c.fillStyle=color;c.textBaseline='top';c.fillText(v.text,x,y);record('Text','type')
  },'Add text')
  if(!pan&&tool==='Fill'){l.bitmap=copy(l.bitmap);fill(l.bitmap,p,color);record(tool,symbols[tool]);return}
  stage.setPointerCapture(e.pointerId)
  drag={id:e.pointerId,p,l,orig:l.bitmap,sel:selection,color,other:right?front.value:back.value,pan,ox,oy,selecting}
  if(pan)return
  if(!selecting){
    l.bitmap=canvas();drag.ctx=l.bitmap.getContext('2d')
    if(isStroke()){
      const c=drag.ink=canvas().getContext('2d')
      c.strokeStyle=c.fillStyle=color;c.lineWidth=size;c.lineCap=c.lineJoin=tool==='Pencil'?'square':'round'
      c.beginPath();c.moveTo(x+.5,y+.5);c.lineTo(x+.51,y+.51);c.stroke()
    }
  }
  preview(p)
}
function preview(q){
  const {p,l,orig,sel,pan,selecting,ctx:c,color,other,ink}=drag
  if(pan){ox=drag.ox+q.u-p.u;oy=drag.oy+q.v-p.v;view();return}
  const dx=q.x-p.x,dy=q.y-p.y,x=clamp(q.x,W),y=clamp(q.y,H)
  if(selecting){
    selection={x:Math.min(x,p.x),y:Math.min(y,p.y),w:Math.abs(x-p.x),h:Math.abs(y-p.y)}
    render();return
  }
  c.clearRect(0,0,W,H);c.save()
  if(tool==='Move'){
    if(sel){
      c.drawImage(orig,0,0);c.clearRect(sel.x,sel.y,sel.w,sel.h);c.drawImage(orig,sel.x,sel.y,sel.w,sel.h,sel.x+dx,sel.y+dy,sel.w,sel.h)
      const left=clamp(sel.x+dx,W),top=clamp(sel.y+dy,H)
      selection={x:left,y:top,w:clamp(sel.x+dx+sel.w,W)-left,h:clamp(sel.y+dy+sel.h,H)-top}
    }else c.drawImage(orig,dx,dy)
  }else{
    c.drawImage(orig,0,0);limit(c);c.globalAlpha=opacity/100
    c.fillStyle=c.strokeStyle=color;c.lineWidth=size;c.lineCap='round'
    if(ink){
      ink.lineTo(q.x+.5,q.y+.5);ink.stroke();ink.beginPath();ink.moveTo(q.x+.5,q.y+.5)
      if(tool==='Eraser')c.globalCompositeOperation='destination-out'
      c.drawImage(ink.canvas,0,0)
    }else if(tool==='Gradient'){
      const g=c.createLinearGradient(p.x,p.y,q.x,q.y);g.addColorStop(0,color);g.addColorStop(1,other);c.fillStyle=g;c.fillRect(0,0,W,H)
    }else{
      c.beginPath()
      if(tool==='Line'){c.moveTo(p.x,p.y);c.lineTo(q.x,q.y)}
      if(tool==='Rectangle')c.rect(p.x,p.y,dx,dy)
      if(tool==='Ellipse')c.ellipse(p.x+dx/2,p.y+dy/2,Math.abs(dx)/2,Math.abs(dy)/2,0,0,Math.PI*2)
      if(filled&&shape())c.fill();else c.stroke()
    }
  }
  c.restore();render()
}
stage.onpointermove=e=>{
  const p=pos(e),inside=p.x>=0&&p.x<W&&p.y>=0&&p.y<H
  $('position').innerHTML=icon('mouse-pointer-2')+(inside?p.x+', '+p.y+' px':'—')
  const d=size*scale
  Object.assign($('cursor').style,{display:inside&&isStroke()?'block':'none',width:d+'px',height:d+'px',top:p.v+'px',left:p.u+'px'})
  if(drag?.id===e.pointerId)preview(p)
}
stage.onpointerleave=()=>{$('cursor').style.display='none'}
stage.onpointerup=e=>{
  if(drag?.id!==e.pointerId)return
  preview(pos(e));const d=drag;drag=null
  if(selection&&(!selection.w||!selection.h))selection=null
  if(d.selecting||d.pan)render();else record(tool,symbols[tool])
}
stage.onpointercancel=()=>{if(drag){drag.l.bitmap=drag.orig;selection=drag.sel;drag=null;render()}}
async function versions(){
  ask('Crease history','<p>Loading repository history…</p>')
  try{
    const response=await fetch('/history.json'),{commits}=await response.json()
    if(!dialog.open)return
    $('fields').replaceChildren()
    const intro=document.createElement('p');intro.textContent='paint / main · Editor source history. Your drawings stay in this browser.';$('fields').append(intro)
    for(const entry of commits){
      const p=document.createElement('p'),code=document.createElement('code')
      code.textContent=entry.id.slice(0,8);p.append(code,'  '+entry.message);$('fields').append(p)
    }
  }catch{$('fields').textContent='Crease history is available on the demo server.'}
}
$('versions').onclick=versions
function allPixels(){selection={x:0,y:0,w:W,h:H};render()}
function flip(horizontal){transform('Flip image',W,H,(c,a)=>{c.translate(horizontal?W:0,horizontal?0:H);c.scale(horizontal?-1:1,horizontal?1:-1);c.drawImage(a,0,0)})}
const click=id=>()=>$(id).click()
const menus={
 File:[['New…',newDoc,'Ctrl N'],['Open…',openFile,'Ctrl O'],['Open sample',()=>guard(sample)],['Save project',save,'Ctrl S'],['Export image…',exportImage,'Ctrl Shift S']],
 Edit:[['Undo',click('undo'),'Ctrl Z'],['Redo',click('redo'),'Ctrl Y'],['Cut',()=>copyArea(true),'Ctrl X'],['Copy',()=>copyArea(),'Ctrl C'],['Paste as layer',paste,'Ctrl V'],['Select all',allPixels,'Ctrl A'],['Deselect',deselect,'Esc'],['Clear',clearArea,'Del']],
 Image:[['Resize…',resize],['Crop to selection',crop],['Rotate 90° clockwise',()=>transform('Rotate',H,W,(c,a)=>{c.translate(H,0);c.rotate(Math.PI/2);c.drawImage(a,0,0)})],['Rotate 90° counterclockwise',()=>transform('Rotate',H,W,(c,a)=>{c.translate(0,W);c.rotate(-Math.PI/2);c.drawImage(a,0,0)})],['Flip horizontal',()=>flip(true)],['Flip vertical',()=>flip(false)],['Flatten',()=>{const a=copy(image);layers=[];at=-1;make('Background').drawImage(a,0,0);record('Flatten')}]],
 Layers:[['New layer',add],['Import from file…',importLayer],['Rename…',rename],['Duplicate',click('duplicate')],['Merge down',click('merge')],['Delete',click('remove')]],
 Adjustments:[['Auto levels',autoLevel],['Brightness…',()=>adjust('Brightness',n=>'brightness('+n+'%)',0,200,120)],['Contrast…',()=>adjust('Contrast',n=>'contrast('+n+'%)',0,300,130)],['Saturation…',()=>adjust('Saturation',n=>'saturate('+n+'%)',0,300,150)],['Hue…',()=>adjust('Hue',n=>'hue-rotate('+n+'deg)',-180,180,90)],['Black and white',()=>effect('Black and white','grayscale(1)')],['Invert colors',invert]],
 Effects:[['Gaussian blur…',()=>adjust('Gaussian blur',n=>'blur('+n+'px)',1,50,5)],['Sepia',()=>effect('Sepia','sepia(1)')],['Soft glow',()=>effect('Soft glow','blur(2px) brightness(1.1) saturate(1.3)')]],
 Help:[['How to use Pigment',()=>ask('Pigment shortcuts','<p>Hover over a tool to see its shortcut. Right-click to use the secondary color. X swaps colors, D resets them. Use [ and ] to change brush size.</p><p>Drag to select pixels, then use Move, Crop or Delete. Double-click an active layer to rename it.</p><p>Scroll to zoom. Hold Space to pan. Press 0 to fit.</p><p>Save a .pigment project to keep layers. Export combines visible layers. Files stay on this device.</p>')],['Crease history',versions]]
}
let menu
function closeMenu(){menu?.remove();menu=null}
document.addEventListener('pointerdown',e=>{if(!e.target.closest('nav,.dropdown'))closeMenu()})
for(const [name,list] of Object.entries(menus)){
  const trigger=btn('',name,()=>{
    const close=menu?.dataset.menu===name;closeMenu();if(close)return
    menu=document.createElement('div');menu.className='dropdown';menu.dataset.menu=name
    const r=trigger.getBoundingClientRect()
    for(const [label,fn,key] of list){
      const b=btn('',label,()=>{closeMenu();fn()},label)
      if(key){const k=document.createElement('small');k.textContent=key;b.append(k)}
      menu.append(b)
    }
    document.body.append(menu);menu.style.top=r.bottom+4+'px';menu.style.left=Math.max(3,Math.min(r.left,innerWidth-menu.offsetWidth-4))+'px'
  },name)
  $('menus').append(trigger)
}
document.addEventListener('keydown',e=>{
  if(dialog.open||drag||e.target.matches('input,select,textarea'))return
  const k=e.key.toLowerCase()
  if(e.ctrlKey||e.metaKey){
    const fn={z:click(e.shiftKey?'redo':'undo'),y:click('redo'),a:allPixels,c:()=>copyArea(),x:()=>copyArea(true),v:clip?paste:null,s:e.shiftKey?exportImage:save,o:openFile,n:newDoc,d:deselect}[k]
    if(fn){e.preventDefault();fn()}return
  }
  if(k===' '){space=true;e.preventDefault();return}
  if(k==='escape'){closeMenu();deselect()}
  if(k==='delete'||k==='backspace')clearArea()
  if(k==='enter'&&tool==='Crop'&&selection)crop()
  if((k==='['||k===']')&&(isStroke()||shape()||tool==='Text'||tool==='Line')){
    size=Math.min(240,Math.max(1,size+(k===']'?1:-1)*Math.max(1,Math.round(size*.1))))
    choose(tool)
  }
  if(k==='0')fit()
  if(k==='x')$('swap').click()
  if(k==='d')$('reset').click()
  if(keys[k])choose(keys[k])
})
window.onkeyup=e=>{if(e.code==='Space')space=false}
window.onblur=()=>space=false
window.onbeforeunload=e=>{if(saved!==undo[step]){e.preventDefault();e.returnValue=true}}
choose('Brush');sample()
