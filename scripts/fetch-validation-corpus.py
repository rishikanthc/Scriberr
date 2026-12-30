"""Download a small, attributed speech-only development corpus (about 100 MB).

FLEURS: Google, CC BY 4.0, validation rows 0/1 in English/French/German.
AMI: AMI Consortium / University of Edinburgh, Carletta et al., MLMI 2005,
CC BY 4.0; ES2004b headset mix and public manual annotations via FluidInference.
Outputs audio, references, SHA-256 hashes and source metadata outside the repo.
"""
import argparse
import array
import hashlib
import json
import math
import pathlib
import random
import subprocess
import urllib.parse
import urllib.request
import wave
import xml.etree.ElementTree as ET
import zipfile

AMI_REVISION = '722d8891643e1e4dc62cfd0d198fa05a1646c3cc'


def download(url, path):
    partial = path.with_suffix(path.suffix + '.partial')
    with urllib.request.urlopen(url, timeout=120) as response, partial.open('wb') as dest:
        while chunk := response.read(1024*1024):
            dest.write(chunk)
    partial.replace(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', required=True, type=pathlib.Path)
    args = parser.parse_args()
    root = args.output.resolve()
    root.mkdir(parents=True, exist_ok=True)
    manifest = []
    for lang in ['en_us', 'fr_fr', 'de_de']:
        query = urllib.parse.urlencode(dict(dataset='google/fleurs', config=lang, split='validation', offset=0, length=2))
        with urllib.request.urlopen('https://datasets-server.huggingface.co/rows?' + query, timeout=60) as response:
            rows = json.load(response)['rows']
        for entry in rows:
            row = entry['row']
            name = f"fleurs-{lang}-{entry['row_idx']}"
            path = root / (name + '.wav')
            download(row['audio'][0]['src'], path)
            manifest.append(dict(id=name, path=str(path), language=lang, reference=row['transcription'],
                                 source='https://huggingface.co/datasets/google/fleurs', split='validation',
                                 row=entry['row_idx'], source_id=row['id'], license='CC BY 4.0',
                                 attribution='Google FLEURS',
                                 asset_path=urllib.parse.urlsplit(row['audio'][0]['src']).path))
    query = urllib.parse.urlencode(dict(dataset='edinburghcstr/ami', config='sdm', split='test', offset=21, length=9))
    with urllib.request.urlopen('https://datasets-server.huggingface.co/rows?' + query, timeout=60) as response:
        rows = json.load(response)['rows']
    for entry in rows:
        if entry['row_idx'] not in (21, 29):
            continue
        row = entry['row']
        name = f"ami-sdm-{entry['row_idx']}"
        path = root / (name + '.wav')
        download(row['audio'][0]['src'], path)
        manifest.append(dict(id=name, path=str(path), language='en', reference=row['text'],
                             source='https://huggingface.co/datasets/edinburghcstr/ami', config='sdm', split='test',
                             row=entry['row_idx'], source_id=row['audio_id'], microphone_id=row['microphone_id'],
                             license='CC BY 4.0', attribution='AMI Consortium / University of Edinburgh'))
    base = f'https://huggingface.co/datasets/FluidInference/ami-corpus-mirror/resolve/{AMI_REVISION}/'
    meeting = root / 'ami-ES2004b.wav'
    archive = root / 'ami-annotations.zip'
    download(base + 'sdm/ES2004b.Mix-Headset.wav', meeting)
    download(base + 'annotations/ami_public_manual_1.6.2.zip', archive)
    words = []
    with zipfile.ZipFile(archive) as contents:
        for name in contents.namelist():
            if '/words/ES2004b.' in '/' + name and name.endswith('.words.xml'):
                for word in ET.fromstring(contents.read(name)).iter('w'):
                    if word.get('starttime') and word.get('endtime') and word.get('punc') != 'true' and word.text:
                        words.append(dict(word=word.text, start_ms=round(float(word.get('starttime'))*1000),
                                          end_ms=round(float(word.get('endtime'))*1000)))
    words.sort(key=lambda w: w['start_ms'])
    assert words, 'AMI annotations missing'
    item = dict(id='ami-ES2004b', path=str(meeting), language='en', reference=' '.join(w['word'] for w in words),
                reference_words=words, source='https://huggingface.co/datasets/FluidInference/ami-corpus-mirror',
                source_revision=AMI_REVISION, license='CC BY 4.0',
                attribution='AMI Consortium / University of Edinburgh, Carletta et al., MLMI 2005')
    manifest.append(item)
    excerpt = root / 'ami-ES2004b-60s.wav'
    subprocess.run(['ffmpeg','-v','error','-y','-ss','60','-i',str(meeting),'-t','60','-ac','1','-ar','16000',str(excerpt)], check=True)
    selected = [dict(w, start_ms=w['start_ms']-60000, end_ms=w['end_ms']-60000)
                for w in words if w['start_ms'] >= 60000 and w['end_ms'] <= 120000]
    manifest.append(dict(item, id='ami-ES2004b-60s', path=str(excerpt), reference_words=selected,
                         reference=' '.join(w['word'] for w in selected), transformation='60–120 seconds of meeting'))
    source = manifest[0]
    raw = subprocess.check_output(['ffmpeg','-v','error','-i',source['path'],'-ac','1','-ar','16000','-f','s16le','pipe:1'])
    samples = array.array('h', raw)
    rms = math.sqrt(sum(x*x for x in samples)/len(samples))
    rng = random.Random(20261229)
    noise = [rng.gauss(0,1) for _ in samples]
    scale = rms / (math.sqrt(sum(x*x for x in noise)/len(noise)) * 10**(10/20))
    mixed = array.array('h', (round(max(-32768,min(32767,x+n*scale))) for x,n in zip(samples,noise)))
    path = root / 'fleurs-en_us-0-noise10db.wav'
    with wave.open(str(path), 'wb') as wav:
        wav.setnchannels(1)
        wav.setsampwidth(2)
        wav.setframerate(16000)
        wav.writeframes(mixed.tobytes())
    manifest.append(dict(source,id='fleurs-en_us-0-noise10db',path=str(path),
                         transformation='seeded Gaussian noise, 10 dB whole-clip RMS SNR; synthetic degradation'))
    for item in manifest:
        item['sha256'] = hashlib.sha256(pathlib.Path(item['path']).read_bytes()).hexdigest()
    (root / 'manifest.json').write_text(json.dumps(manifest, indent=2, ensure_ascii=False))
    print(f'Created {len(manifest)} corpus entries in {root}')


if __name__ == '__main__':
    main()
