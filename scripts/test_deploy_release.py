import argparse
import copy
import hashlib
import os
import sys
import tempfile
from pathlib import Path
import unittest

import deploy_release as deploy


class DeployTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        self.path=Path(self.tmp.name)/'artifact'; self.path.write_bytes(b'reviewed')
        self.args=argparse.Namespace(host='example-host', artifact=self.path, installer=self.path,
                                    sha256=hashlib.sha256(b'reviewed').hexdigest(),
                                    installer_sha256=hashlib.sha256(b'reviewed').hexdigest(),
                                    version='v1.2.3', revision='a'*40)
        self.envelope={'command':'version','ok':True,'result':{
            'version':'v1.2.3', 'schema_version':'1.0', 'go_version':'go1.24.0',
            'target':'darwin/arm64',
            'exit_codes':{'success':0,'usage':1,'refusal':2,'partial':3,'config':4,'operational':5},
            'provenance':{
                'revision':'a'*40,'modified':False,'source':'release_linker',
                'artifact_path':'/Users/example/.local/bin/hostctl',
                'artifact_sha256':'sha256:'+self.args.sha256,
                'artifact_assurance':'file_at_executable_path',
                'artifact_constraint':'file_observation_only_not_loaded_memory_or_signature_verification'}}}

    def test_exact_provenance_required(self):
        deploy.validate(self.args); deploy.verify_version(self.envelope,self.args)
        for key,value in [('revision','b'*40),('modified',True),('artifact_sha256','sha256:'+'0'*64)]:
            bad=copy.deepcopy(self.envelope);bad['result']['provenance'][key]=value
            with self.assertRaises(ValueError): deploy.verify_version(bad,self.args)
        self.path.write_bytes(b'changed')
        with self.assertRaises(ValueError): deploy.validate(self.args)

    def test_version_probe_requires_current_schema(self):
        for result_change in ({'schema_version': '0.9'}, {'go_version': None},
                              {'target': 'freebsd/amd64'}, {'exit_codes': {'success': 0}},
                              {'provenance': {'revision': 'a' * 40, 'modified': False}}):
            with self.subTest(result_change=result_change):
                bad = copy.deepcopy(self.envelope)
                bad['result'].update(result_change)
                with self.assertRaises(ValueError):
                    deploy.verify_version(bad, self.args)

    def test_bounded_command_output_and_regular_artifact(self):
        with self.assertRaises(ValueError):
            deploy.run_bounded([sys.executable, '-c', 'print("x" * 4096)'], timeout=5, limit=128)
        target = self.tmp.name + '/target'
        with open(target, 'wb') as stream:
            stream.write(b'reviewed')
        link = self.tmp.name + '/link'
        os.symlink(target, link)
        self.args.artifact = Path(link)
        with self.assertRaises(ValueError):
            deploy.validate(self.args)

    def test_preflight_cannot_activate_and_activation_rechecks(self):
        stage='/tmp/hostctl-deploy.abcdef'
        probe=deploy.install_script(stage,self.args)
        self.assertNotIn('>install-output.txt',probe)
        apply=deploy.install_script(stage,self.args,activate=True)
        self.assertLess(apply.index('codesign --verify'),apply.index('>install-output.txt'))
        self.assertLess(apply.index('test "$artifact_hash"'),apply.index('>install-output.txt'))
        self.assertNotIn('kickstart',apply)
        self.assertNotIn('storage auto',apply)
        self.assertIn('--check',apply)

    def test_host_is_never_shell_code(self):
        self.args.host='host; touch /tmp/unwanted'
        with self.assertRaises(ValueError): deploy.validate(self.args)

if __name__=='__main__': unittest.main()
