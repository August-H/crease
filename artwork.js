// An original, seeded screen-print landscape. Every plane is an editable bitmap.
function alpine(make){
  let seed=372,c
  function random(){seed=(Math.imul(seed,1664525)+1013904223)>>>0;return seed/4294967296}
  const range=(a,b)=>a+random()*(b-a)
  function poly(color,pts){
    c.fillStyle=color;c.beginPath()
    for(let i=0;i<pts.length;i+=2)c.lineTo(pts[i],pts[i+1])
    c.closePath();c.fill()
  }
  function oval(color,x,y,w,h){c.fillStyle=color;c.beginPath();c.ellipse(x,y,w,h,0,0,Math.PI*2);c.fill()}
  function gradient(y,end,...colors){
    const g=c.createLinearGradient(0,y,0,end)
    colors.forEach((v,i)=>g.addColorStop(i/(colors.length-1),v));return g
  }
  function pines(x,y,h,color){
    const width=h*range(.12,.21)
    poly(color,[x-h*.013,y,x,y-h,x+h*.016,y])
    for(let i=0;i<24;i++){
      const t=(i+1)/26,top=y-h*(1-t*.88),w=width*(.08+t)*range(.47,1.14)
      for(let side of [-1,1]){
        const dx=w*side*range(.65,1.1)
        poly(color,[x,top-h*.14,x+dx*.45,top-h*.033,x+dx*.36,top-h*.045,x+dx,top+h*range(.005,.055),x+dx*.52,top+h*.032,x+dx*.67,top+h*.057,x,top+h*.029])
      }
    }
  }
  function ridge(color,points,height){
    poly(color,points)
    for(let i=2;i<points.length-2;i+=2){
      for(let x=points[i-2];x<points[i];x+=range(2,6)){
        const y=points[i-1]+(points[i+1]-points[i-1])*(x-points[i-2])/(points[i]-points[i-2])
        pines(x,y+3,range(.18,1.1)*height,color)
      }
    }
  }
  function paper(amount){
    const img=c.getImageData(0,0,1200,840),v=img.data
    for(let i=0;i<v.length;i+=4){
      const d=(random()+random()-1)*amount
      if(v[i+3]){v[i]+=d;v[i+1]+=d;v[i+2]+=d}
    }
    c.putImageData(img,0,0)
  }
  c=make('Sky')
  c.fillStyle=gradient(0,500,'#56adc1','#a8d7cd','#ffe3ab','#ffbc84');c.fillRect(0,0,1200,840)
  oval('#ff7046',789,235,127,127)
  function cloud(x,y,w,h){
    c.save();c.translate(x,y);c.scale(w,h)
    c.fillStyle='#fff1cb';c.beginPath()
    c.moveTo(0,0);c.quadraticCurveTo(.15,-.13,.23,-.14)
    c.bezierCurveTo(.29,-.43,.33,-.33,.38,-.37)
    c.bezierCurveTo(.43,-.96,.5,-1.1,.57,-.71)
    c.quadraticCurveTo(.61,-.8,.67,-.46)
    c.quadraticCurveTo(.74,-.54,.79,-.22)
    c.lineTo(1,0);c.fill();c.restore()
    for(let i=0;i<6;i++)oval('#fff0c9',x+w*range(.1,.85),y+range(3,23),range(22,w*.26),range(.5,2.6))
  }
  cloud(-85,171,462,65);cloud(882,202,381,49);cloud(512,267,343,29);cloud(212,218,232,19)
  for(const [x,y,s] of [[615,141,14],[663,111,10],[582,102,8],[703,154,7]]){
    c.beginPath();c.moveTo(x-s,y);c.quadraticCurveTo(x-s*.4,y-1,x,y+s*.38);c.quadraticCurveTo(x+s*.4,y-2,x+s,y-3);c.lineWidth=s*.17;c.strokeStyle='#173e50';c.stroke()
  }
  paper(15)
  c=make('Peaks & lake')
  poly('#83acb0',[0,282,212,347,307,261,440,393,576,330,676,359,795,282,835,320,970,230,1140,340,1200,253,1200,555,0,555])
  poly('#507f93',[0,250,133,320,224,268,293,322,360,297,487,150,522,196,535,193,606,274,625,268,737,402,913,300,974,337,1083,206,1200,274,1200,568,0,568])
  poly('#275572',[0,293,134,326,222,270,154,376,302,335,392,283,487,150,451,265,481,242,443,320,532,269,606,274,520,347,624,269,735,403,678,441,850,395,924,310,982,363,1083,206,1051,331,1200,268,1200,572,0,572])
  poly('#fff2cd',[271,373,351,300,363,293,411,235,431,226,487,150,522,196,535,193,606,274,625,268,687,345,624,304,583,309,600,291,551,277,532,248,505,236,487,194,454,251,430,259,398,301,404,277,350,337,327,332])
  poly('#ffbb87',[488,153,519,197,535,193,606,274,576,260,533,223,544,251,514,217,527,236,506,222])
  poly('#94c6c6',[451,247,487,166,475,225,465,221,439,277,409,301,432,255])
  poly('#d1dfcf',[565,310,626,270,593,309,552,336,503,383])
  poly('#fff1cd',[971,344,1057,235,1083,206,1121,228,1170,256,1101,242,1110,265,1075,241,1038,306,1044,272])
  for(let j=0;j<75;j++){
    const x=range(256,705), y=range(330,433)+Math.abs(464-x)*.17
    poly('#7195a055',[x,y,x-44,y+range(22,55),x-14,y+8])
  }
  ridge('#427d83',[0,339,251,377,423,464,561,483,777,429,908,380,1095,365,1200,342,1200,546,0,546],19)
  ridge('#215764',[0,358,148,405,282,425,375,465,486,500,638,513,794,473,923,461,1038,399,1200,350,1200,543,0,543],37)
  c.fillStyle=gradient(517,840,'#9ad9c9','#43b2b2','#167b8d','#105268');c.fillRect(0,517,1200,323)
  for(let j=0;j<670;j++){
    const x=range(0,1200),y=range(519,840),w=range(4,87)
    oval(random()<.45?'#dbf0ce60':'#14596e45',x,y,w,range(.4,1.9))
  }
  for(let j=0;j<150;j++){
    const y=range(518,788)
    oval(random()<.42?'#fff1ac':'#ffbc71',range(741,840),y,range(7,84)*(840-y)/300,range(.5,2.5))
  }
  paper(20)
  c=make('Evergreens')
  ridge('#103e49',[0,350,142,429,238,485,395,535,503,543,503,548,0,558],64)
  ridge('#153f47',[836,540,944,526,1055,488,1200,441,1200,551,834,548],76)
  for(let j=0;j<40;j++){
    const x=range(16,312)
    pines(x,range(631,663)+x*.24,range(98,290)*(1.2-x/440),'#104352')
  }
  const ink='#082e3b'
  poly(ink,[0,607,166,645,290,688,385,751,504,769,574,827,732,840,0,840])
  poly(ink,[1200,563,1123,619,1011,705,970,755,907,774,836,840,1200,840])
  for(const [x,y,h] of [[31,727,642],[119,710,484],[205,720,389],[267,748,259],[342,788,145],[1017,794,218],[1082,775,372],[1178,765,515],[921,842,98]])pines(x,y,h,ink)
  for(let j=0;j<300;j++){
    const x=range(0,1200),y=786+Math.sin(x/345)*94
    if(x<521||x>936)oval(random()<.5?'#185653':'#387566',x,range(y,860),range(3,13),range(2,7))
  }
  paper(14)
  c=make('Sailboat')
  const x=695,y=650
  oval('#155467',x,y+4,68,4)
  poly('#982f25',[x-54,y-13,x+54,y-13,x+36,y+3,x-33,y+3])
  poly('#ff7239',[x-55,y-14,x+56,y-14,x+42,y-5,x-47,y-5])
  c.fillStyle='#163449';c.fillRect(x-4,y-106,3,92)
  poly('#fff6d9',[x-8,y-101,x-10,y-20,x-52,y-20])
  poly('#ff5428',[x+1,y-94,x+44,y-21,x+1,y-21])
  poly('#fc6136',[x-4,y-106,x-30,y-102,x-4,y-98])
  for(let j=0;j<42;j++){
    const k=range(9,85);oval(j%2?'#ff8248aa':'#fff1be99',x+range(-40,41)*(1-k/90),y+k,range(3,16),range(.6,1.7))
  }
  paper(12)
}
