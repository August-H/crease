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
function add(){make('Layer '+(layers.length+1));record('New layer','plus');$('layers').firstChild.scrollIntoView({block:'nearest'})}
$('add').onclick=add
$('remove').onclick=()=>{if(layers.length>1){layers.splice(at,1);at=Math.max(0,at-1);record('Delete layer','trash-2')}}
$('duplicate').onclick=()=>{const l=layers[at];layers.splice(++at,0,{...l,name:l.name+' copy'});record('Duplicate layer','copy')}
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
function resize(){ask('Resize image',dims(),v=>transform('Resize image',+v.w,+v.h,(c,a)=>c.drawImage(a,0,0,+v.w,+v.h)),'Resize')}
function crop(){
  if(!selection)return choose('Crop')
  const {x,y,w,h}=selection;transform('Crop',w,h,(c,a)=>c.drawImage(a,-x,-y));choose('Select')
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
  if(!clip)return toast('Copy pixels first')
  const {a,x,y}=clip;make('Pasted pixels').drawImage(a,x<W?x:0,y<H?y:0);selection=null;record('Paste','copy');choose('Move')
}
window.addEventListener('paste',async e=>{
  if(dialog.open||!e.clipboardData.files.length)return
  try{const a=await createImageBitmap(e.clipboardData.files[0]);clip={a,x:0,y:0};paste()}catch{toast('Could not paste image')}
})
