import argparse, subprocess, tempfile, pathlib, json, os, time, urllib.request, urllib.error, http.cookiejar, wave, io, socket, secrets, signal
parser=argparse.ArgumentParser(description='Opt-in live ASR smoke test using a temporary Scriberr instance and synthetic silence. Credentials come from the normal environment/configuration.')
parser.add_argument('--config',required=True,type=pathlib.Path)
parser.add_argument('--binary',default='bin/scriberr',type=pathlib.Path)
parser.add_argument('--model',default='parakeet-tdt')
parser.add_argument('--exercise-model-control',action='store_true',help='Explicitly unload and reload the selected shared model; requires a registration and management support.')
args=parser.parse_args()
with tempfile.TemporaryDirectory(prefix='scriberr-smoke-') as tmp:
 tmp=pathlib.Path(tmp)
 cfg=json.loads(args.config.read_text())
 with socket.socket() as s:
  s.bind(('127.0.0.1',0));port=s.getsockname()[1]
 base=f'http://127.0.0.1:{port}'
 cfg.update(data_dir=str(tmp/'data'),listen=f'127.0.0.1:{port}',origin=base)
 path=tmp/'config.json';path.write_text(json.dumps(cfg))
 command=[str(args.binary.resolve())]
 password=secrets.token_urlsafe(24)
 r=subprocess.run(command+['create-admin','--config',str(path),'--username','smokeadmin','--password-stdin'],input=password+'\n',capture_output=True,text=True)
 assert r.returncode==0,'bootstrap failed'
 env=dict(os.environ)
 cookies=http.cookiejar.CookieJar();opener=urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cookies))
 def request(method,route,data=None,typ='application/json'):
  body=json.dumps(data).encode() if data is not None and typ=='application/json' else data
  req=urllib.request.Request(base+route,data=body,method=method,headers={'X-Scriberr-Request':'1','Content-Type':typ})
  with opener.open(req,timeout=30) as resp:
   b=resp.read()
   return json.loads(b) if 'application/json' in resp.headers.get('Content-Type','') else b
 log=(tmp/'server.log').open('wb')
 proc=None
 def start():
  p=subprocess.Popen(command+['serve','--config',str(path)],env=env,stdout=log,stderr=log)
  for _ in range(100):
   if p.poll() is not None: raise AssertionError('server startup failed')
   try:request('GET','/health/ready');return p
   except Exception:time.sleep(.1)
  raise AssertionError('server readiness timed out')
 try:
  proc=start()
  request('POST','/api/v1/session',{'username':'smokeadmin','password':password})
  profile=request('POST','/api/v1/transcription-profiles',{'name':'Smoke silence','model_id':args.model,'options':{'word_timestamps':True}})
  request('PUT','/api/v1/me/preferences',{'auto_transcribe':True,'default_profile_id':profile['id']})
  buf=io.BytesIO()
  with wave.open(buf,'wb') as w:w.setnchannels(1);w.setsampwidth(2);w.setframerate(16000);w.writeframes(bytes(32000))
  wav=buf.getvalue();boundary='scriberr-smoke-boundary'
  body=(f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="silence.wav"\r\nContent-Type: audio/wav\r\n\r\n').encode()+wav+f'\r\n--{boundary}--\r\n'.encode()
  uploaded=request('POST','/api/v1/media',body,'multipart/form-data; boundary='+boundary)
  runid=uploaded['transcription_run_id'];run=None
  for _ in range(180):
   run=request('GET','/api/v1/transcriptions/'+runid)
   if run['status'] in ['succeeded','failed','cancelled']:break
   time.sleep(1)
  assert run['status']=='succeeded', 'transcription status '+run['status']+' '+run.get('error_code','')
  result=request('GET','/api/v1/transcriptions/'+runid+'/transcript')
  assert isinstance(result['text'],str)
  assert request('GET','/api/v1/media/'+uploaded['id']+'/content')==wav
  proc.send_signal(signal.SIGTERM);proc.wait(timeout=35);proc=None
  proc=start()
  assert request('GET','/api/v1/transcriptions/'+runid)['status']=='succeeded'
  assert request('GET','/api/v1/transcriptions/'+runid+'/transcript')==result
  state=request('GET','/api/v1/admin/inference')
  if args.exercise_model_control:
   assert state.get('upstream',{}).get('ui_management'), 'management not enabled'
   observed=request('GET','/api/v1/transcription-models')['items']
   assert next(m for m in observed if m['id']==args.model)['loaded'], 'control smoke expects an initially loaded model'
   def control(action):
    operation=request('POST','/api/v1/admin/inference/models/'+args.model+'/'+action)
    for _ in range(180):
     operation=request('GET','/api/v1/admin/inference/operations/'+operation['id'])
     if operation['status']!='running':break
     time.sleep(1)
    assert operation['status']=='succeeded', 'control '+action+' '+operation.get('error_code','')
   try:
    control('unload')
    models=request('GET','/api/v1/transcription-models')['items']
    assert not next(m for m in models if m['id']==args.model)['loaded'], 'unload not observed'
   finally:
    control('load')
   models=request('GET','/api/v1/transcription-models')['items']
   assert next(m for m in models if m['id']==args.model)['loaded'], 'reload not observed'
   print('Explicit unload/load and restored residency: passed')
  print(json.dumps({'automatic_upload':'passed','live_asr':'passed','original_bytes':'preserved','restart_persistence':'passed','management_enabled':state.get('upstream',{}).get('ui_management'),'input':'one second synthetic silence; no accuracy assessment'}))
 finally:
  if proc is not None and proc.poll() is None:proc.send_signal(signal.SIGTERM);proc.wait(timeout=35)
  log.close()
