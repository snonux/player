import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { runInNewContext } from 'node:vm';

// qw4: an M3U path held by two readable libraries answers 409 with the
// candidate libraries. The production import dialog must offer them as a
// required choice and retry preview and import with library_id; a
// single-match import sends no library_id at all.
const field=(extra={})=>({value:'',checked:false,disabled:false,required:false,hidden:false,focus(){this.focused=true;},...extra});
const path=field({name:'path',value:'Music/list.m3u8'}),base=field({name:'base',value:'folder'}),follow=field({name:'follow'});
const library=Object.defineProperty(field({name:'library'}),'innerHTML',{set(v){this.html=v;},get(){return this.html||'';}});
const chooser={hidden:true},summary={set innerHTML(v){this.html=v;},textContent:''},submit={disabled:false,textContent:''},error={textContent:''};
const form={elements:{path,base,follow,library},
 querySelector:s=>({'[type=submit]':submit,'[data-summary]':summary,'[data-library]':chooser})[s],
 querySelectorAll:()=>[path,base,follow,library]};
const modal={querySelector:s=>s==='form'?form:s==='[data-error]'?error:null};
const requests=[];let respond;
const conflict=Object.assign(new Error('This playlist file exists in more than one music library you can access. Choose the library to import it from.'),
 {status:409,data:{libraries:[{id:1,name:'Main'},{id:4,name:'Archive <old>'}]}});
const api={importPlaylist:async body=>{requests.push({...body});return respond(body);}};
const source=(await readFile(new URL('../views/music-playlists.js',import.meta.url),'utf8'))
 .replace(/^import .*;\n/gm,'').replace(/export /g,'');
const html=(strings,...values)=>String.raw({raw:strings},...values);
const esc=s=>String(s).replace(/</g,'&lt;').replace(/>/g,'&gt;');
let open=true;
const context={API:api,html,t:s=>s,ui:s=>s,plural:()=>'',uiCount:()=>'',esc,toast:()=>{},console,
 testDialog:()=>({modal,alive:()=>open,close:()=>{open=false;}})};
runInNewContext(source+'\ndialog=testDialog;open=id=>{globalThis.opened=id;};globalThis.importDialog=importPlaylist;',context);
context.importDialog(()=>true);
const send=()=>form.onsubmit({preventDefault(){}});

// Ambiguous preview: the chooser appears with both libraries, required, focused.
respond=()=>{throw conflict;};
await send();
assert.equal('library_id' in requests[0],false,'first preview names no library');
assert.equal(chooser.hidden,false,'409 with libraries shows the chooser');
assert.equal(library.required,true,'a library must be chosen before retrying');
assert.match(library.html,/value="1"[^>]*>Main</);
assert.match(library.html,/value="4"[^>]*>Archive &lt;old&gt;</,'library names are escaped');
assert.match(error.textContent,/more than one music library/,'the server text stays visible');
assert.equal(library.disabled,false,'the chooser is usable after the request');

// Editing the path drops the stale choice; the same path conflicts again.
form.oninput({target:path});
assert.equal(chooser.hidden,true,'a new path drops the previous library choice');
assert.equal(library.required,false);
await send();
assert.equal('library_id' in requests[1],false,'a hidden chooser sends no library');
assert.equal(chooser.hidden,false);

// Choosing a library retries preview and import with library_id.
library.value='4';form.onchange({target:library});
respond=body=>({name:'List',available:1,unavailable:0,rejected:0,unavailable_lines:[],fingerprint:'fp4'});
await send();
assert.equal(requests[2].library_id,4,'preview names the chosen library');
assert.equal(requests[2].preview,true);
respond=()=>({playlist:{playlist_id:'pl_new'}});
await send();
assert.equal(requests[3].library_id,4,'import names the same library');
assert.equal(requests[3].fingerprint,'fp4');
assert.equal(open,false,'a successful import closes the dialog');

// A fresh dialog with a single-match path sends no library_id.
open=true;chooser.hidden=true;library.html='';library.value='';
context.importDialog(()=>true);
respond=()=>({name:'List',available:1,unavailable:0,rejected:0,unavailable_lines:[],fingerprint:'fp'});
await send();
assert.equal('library_id' in requests[4],false,'single-match preview is unchanged');
assert.equal(chooser.hidden,true);
console.log('M3U import offers the conflicting libraries and retries with library_id PASS');
