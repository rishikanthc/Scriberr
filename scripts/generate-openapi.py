"""Build the checked-in public API contract. Run after changing endpoint schemas."""
import json
from pathlib import Path

def obj(properties, required=()):
    return {'type':'object','properties':properties,'required':list(required),'additionalProperties':False}
def ref(name): return {'$ref': '#/components/schemas/'+name}
def string(**kw): return {'type':'string',**kw}
idtype=string(format='uuid')
options=obj({'language':string(maxLength=32),'word_timestamps':{'type':'boolean'},'max_tokens':{'type':'integer','minimum':0,'maximum':100000},'chunk_mode':string(enum=['auto','fixed','vad','none']),'chunk_seconds':{'type':'number','minimum':0,'maximum':120,'description':'Parakeet VAD maximum chunk duration in seconds; zero omits the override. Fixed-window duration is an upstream session setting, not this request field.'}})
schemas={
 'Error':obj({'error':obj({'code':string(),'message':string()},['code','message'])},['error']),
 'User':obj({'id':idtype,'username':string(),'role':string(enum=['admin','user']),'disabled_at':{'type':['integer','null']},'created_at':{'type':'integer'}}),
 'Media':obj({'id':idtype,'name':string(),'original_filename':string(),'content_type':string(),'size_bytes':{'type':'integer'},'created_at':{'type':'integer'},'transcription_run_id':idtype}),
 'Options':options,
 'ProfileInput':obj({'name':string(minLength=1,maxLength=100),'model_id':string(),'options':ref('Options'),'revision':{'type':'integer','minimum':1}},['name','model_id','options']),
 'Preferences':obj({'auto_transcribe':{'type':'boolean'},'default_profile_id':{'type':['string','null'],'format':'uuid'}},['auto_transcribe','default_profile_id']),
 'Profile':obj({'id':idtype,'name':string(),'revision':{'type':'integer'},'model_id':string(),'options':ref('Options'),'created_at':{'type':'integer'},'updated_at':{'type':'integer'}}),
 'Snapshot':obj({'profile_id':idtype,'profile_name':string(),'profile_revision':{'type':'integer'},'model_id':string(),'family':string(),'mode':string(),'options':ref('Options'),'schema_version':{'type':'integer'}}),
 'Run':obj({'id':idtype,'media_id':idtype,'profile_id':{'type':['string','null']},'snapshot':ref('Snapshot'),'trigger':string(),'retry_of':{'type':['string','null']},'status':string(enum=['queued','running','cancelling','cancelled','failed','succeeded']),'phase':string(),'created_at':{'type':'integer'},'started_at':{'type':'integer'},'finished_at':{'type':'integer'},'error_code':string(),'provenance':ref('Provenance')}),
 'TimingQuality':obj({'entries_beyond_audio':{'type':'integer','minimum':0},'max_overrun_ms':{'type':'integer','minimum':0},'start_regressions':{'type':'integer','minimum':0}},['entries_beyond_audio','max_overrun_ms','start_regressions']),
 'Provenance':{'type':'object','properties':{'input_duration_ms':{'type':'integer','minimum':0},'upstream_duration_ms':{'type':['integer','null']},'timing_quality':ref('TimingQuality')},'description':'Execution metadata. Timing diagnostics are present for new successful runs; older runs may lack them. Additional engine and input properties are retained.'},
 'Transcript':obj({'text':string(),'language':string(),'duration_ms':{'type':'integer','description':'Prepared audio duration, rounded up to milliseconds, for new runs. Older runs may contain upstream-reported duration or omit it.'},'words':{'type':'array','items':ref('Word')}}),
 'Word':obj({'word':string(),'start_ms':{'type':'integer'},'end_ms':{'type':'integer'},'confidence':{'type':'number'}}),
 'Operation':obj({'id':idtype,'kind':string(enum=['load','unload']),'model_id':string(),'status':string(),'error_code':string(),'created_at':{'type':'integer'},'finished_at':{'type':'integer'}}),
 'Runtime':obj({'paused':{'type':'boolean'},'uncertain':{'type':'boolean'},'in_flight':{'type':'boolean'},'available':{'type':'boolean'},'upstream':{'type':'object'},'automatic_unload':{'type':'boolean'}}),
 'Model':{'type':'object','properties':{'id':string(),'family':string(),'mode':string(),'loaded':{'type':['boolean','null']},'available':{'type':'boolean'},'input_sample_rate':{'type':'integer'},'input_channels':{'type':'integer'},'word_timestamps':{'type':'boolean'},'language_selection':{'type':'boolean'},'chunking':{'type':'boolean'}}}
}
paths={}
def add(method,path,summary,response=None,status=200,body=None,public=False,page=False):
    op={'summary':summary,'operationId':method+'_'+path.replace('/','_').replace('{','').replace('}',''),'security':[] if public else [{'session':[]}], 'responses':{str(status):{'description':'Success'}}}
    params=[]
    for part in path.split('/'):
        if part.startswith('{'):params.append({'in':'path','name':part[1:-1],'required':True,'schema':string()})
    if method not in ['get','head']:
        params.append({'in':'header','name':'X-Scriberr-Request','required':True,'schema':string(const='1')})
    if page:params.extend([{'in':'query','name':'cursor','schema':string()},{'in':'query','name':'limit','schema':{'type':'integer','default':50,'minimum':1,'maximum':100}}])
    if params:op['parameters']=params
    if response:op['responses'][str(status)]['content']={'application/json':{'schema':response}}
    for code in ['400','401','403','404','409','413','415','429','500','501','502','503','507']:op['responses'][code]={'description':'Error','content':{'application/json':{'schema':ref('Error')}}}
    if body:op['requestBody']={'required':True,'content':{'application/json':{'schema':body}}}
    if '/admin/' in path:op['x-required-role']='admin'
    paths.setdefault(path,{})[method]=op
    return op

def pageof(name,integer=False):return obj({'items':{'type':'array','items':ref(name)},'next_cursor':{'type':['integer','null']} if integer else string()})
p='/api/v1'
add('post',p+'/session','Sign in',ref('User'),body=obj({'username':string(),'password':string()},['username','password']),public=True)
add('get',p+'/session','Current user',ref('User'))
add('delete',p+'/session','Sign out',status=204)
add('put',p+'/me/password','Change password and revoke sessions',status=204,body=obj({'current_password':string(),'new_password':string(minLength=12,maxLength=1024)},['current_password','new_password']))
add('get',p+'/admin/users','List accounts',pageof('User'),page=True)
add('post',p+'/admin/users','Create account',ref('User'),201,body=obj({'username':string(),'password':string(),'role':string(enum=['admin','user'])},['username','password']))
add('patch',p+'/admin/users/{id}','Update account',ref('User'),body=obj({'username':string(),'role':string(enum=['admin','user']),'disabled':{'type':'boolean'}}))
add('put',p+'/admin/users/{id}/password','Reset account password',status=204,body=obj({'password':string()},['password']))
up=add('post',p+'/media','Upload one original and optionally queue transcription',ref('Media'),201)
up['parameters'] += [{'in':'query','name':'transcription','schema':string(enum=['default','skip','profile'],default='default')},{'in':'query','name':'profile_id','schema':idtype}]
up['requestBody']={'required':True,'content':{'multipart/form-data':{'schema':obj({'file':string(format='binary')},['file'])}}}
add('get',p+'/media','List recordings',pageof('Media'),page=True)
add('get',p+'/media/{id}','Get recording',ref('Media'))
add('patch',p+'/media/{id}','Rename recording',ref('Media'),body=obj({'name':string(minLength=1,maxLength=255)},['name']))
op=add('delete',p+'/media/{id}','Delete recording; conflicts with active runs',status=204);op['responses']['202']={'description':'Physical cleanup pending'}
for method in ['get','head']:
    op=add(method,p+'/media/{id}/content','Download original with byte-range support');op['responses']['200']['content']={'application/octet-stream':{'schema':string(format='binary')}};op['responses']['206']={'description':'Partial content'}
add('get',p+'/transcription-models','Configured allowed models and observed availability',obj({'items':{'type':'array','items':ref('Model')}}))
add('get',p+'/transcription-profiles','List private profiles',pageof('Profile'),page=True)
add('post',p+'/transcription-profiles','Create profile',ref('Profile'),201,ref('ProfileInput'))
add('get',p+'/transcription-profiles/{id}','Get private profile',ref('Profile'))
add('patch',p+'/transcription-profiles/{id}','Replace profile fields using expected revision',ref('Profile'),body=ref('ProfileInput'))
add('delete',p+'/transcription-profiles/{id}','Delete profile unless it is a saved default',status=204)
add('get',p+'/me/preferences','Get automation preferences',ref('Preferences'))
add('put',p+'/me/preferences','Replace automation preferences',ref('Preferences'),body=ref('Preferences'))
for path,body,summary in [(p+'/media/{id}/transcriptions',obj({'profile_id':idtype},['profile_id']),'Queue transcription'),(p+'/transcriptions/{id}/retry',None,'Retry using original snapshot')]:
    op=add('post',path,summary,ref('Run'),202,body);op['parameters'].append({'in':'header','name':'Idempotency-Key','schema':string(maxLength=128)})
add('get',p+'/media/{id}/transcriptions','List recording runs',pageof('Run'),page=True)
add('get',p+'/transcriptions/{id}','Get owned run',ref('Run'))
op=add('post',p+'/transcriptions/{id}/cancel','Cancel owned run',ref('Run'),202);op['responses']['200']={'description':'Already cancelled or cancelled before execution','content':{'application/json':{'schema':ref('Run')}}}
add('get',p+'/transcriptions/{id}/transcript','Get successful transcript',ref('Transcript'))
add('get',p+'/transcriptions/{id}/words','Get paginated word timestamps',pageof('Word',True),page=True)
add('get',p+'/admin/inference','Runtime status',ref('Runtime'))
add('put',p+'/admin/inference/dispatch','Pause or resume dispatch; explicitly acknowledge uncertainty after external reconciliation',status=204,body=obj({'paused':{'type':'boolean'},'acknowledge_uncertain':{'type':'boolean'}},['paused']))
for action in ['load','unload']:add('post',p+'/admin/inference/models/{id}/'+action,action.title()+' shared model through verified upstream API',ref('Operation'),202)
add('get',p+'/admin/inference/operations/{id}','Get runtime operation',ref('Operation'))
for path in ['/health/live','/health/ready']:add('get',path,'Core health',obj({'status':string()}),public=True)
add('get',p+'/openapi.json','Read API contract',{'type':'object'},public=True)
doc={'openapi':'3.1.0','info':{'title':'Scriberr Core API','version':'2.0.0-development','description':'Cookie authentication. Browser writes require exact configured Origin and X-Scriberr-Request: 1. No CORS. Profile PATCH replaces all editable fields and checks revision. Shared runtime load requires configured registration and upstream management support.'},'paths':paths,'components':{'securitySchemes':{'session':{'type':'apiKey','in':'cookie','name':'scriberr_session'}},'schemas':schemas}}
Path('internal/httpapi/openapi.json').write_text(json.dumps(doc,indent=2)+'\n')
