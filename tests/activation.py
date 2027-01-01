"""Black-box interrupted-login fixtures. Pass the absolute path of a test binary."""
import base64
import fcntl
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest

BINARY = str(Path(sys.argv.pop(1)).resolve())


def write(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data))
    path.chmod(0o600)


def codex(name):
    claims = {"email": name+"@example.org", "https://api.openai.com/auth": {"chatgpt_account_id": name}}
    token = base64.urlsafe_b64encode(json.dumps(claims).encode()).decode().rstrip("=")
    return {"auth_mode":"chatgpt", "tokens":{"id_token":"fixture."+token+".fake",
        "access_token":"old-"+name, "refresh_token":"refresh-"+name, "account_id":name},
        "last_refresh":"2026-01-01T00:00:00Z"}


class Activation(unittest.TestCase):
    def setUp(self):
        home = tempfile.TemporaryDirectory()
        self.addCleanup(home.cleanup)
        self.h = Path(home.name)
        self.env = {"HOME":str(self.h), "PATH":f"{self.h}:/usr/bin:/bin", "TMPDIR":str(self.h),
                    "HTTPS_PROXY":"http://127.0.0.1:1", "HTTP_PROXY":"http://127.0.0.1:1"}
        self.r = self.h / ".codex"
        self.p = self.r / "profiles"
        for name in ("anna", "bob", "cam"):
            write(self.p/name/"auth.json",codex(name))
        write(self.r/"auth.json",codex("anna"))
        (self.p/".current_profile").write_text("anna")

    def run_tool(self, *args):
        return subprocess.run([BINARY, *args], env=self.env, capture_output=True, timeout=12)

    def spawn(self, *args):
        process = subprocess.Popen([BINARY, *args], env=self.env, start_new_session=True,
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        def finish():
            if process.poll() is None:
                os.killpg(process.pid,signal.SIGKILL)
                process.wait()
        self.addCleanup(finish)
        return process

    def claude(self, custom=False):
        root=self.h/("custom" if custom else ".claude")
        if custom:
            self.env["CLAUDE_CONFIG_DIR"]=str(root)
        for i,name in enumerate(("anna","bob"),1):
            d=root/"profiles"/name
            write(d/"credentials.json",{"claudeAiOauth":{"accessToken":name,"refreshToken":"refresh-"+name,"expiresAt":i*1000}})
            write(d/"meta.json",{"email":name+"@example.org","orgUuid":name})
            write(d/"oauthAccount.json",{"emailAddress":name+"@example.org","organizationUuid":name})
        shutil.copy(root/"profiles/anna/credentials.json",root/".credentials.json")
        write((root if custom else self.h)/".claude.json",{"oauthAccount":json.loads((root/"profiles/anna/oauthAccount.json").read_text())})
        (root/"profiles/.current_profile").write_text("anna")
        return root

    @unittest.skipUnless(sys.platform=="linux","Linux Claude file store")
    def test_interrupted_claude(self):
        root=self.claude()
        shutil.copy(root/"profiles/bob/credentials.json",root/".credentials.json")
        self.assertEqual(self.run_tool("switch","bob","--yes").returncode,0)
        self.assertEqual(json.loads((root/"profiles/anna/credentials.json").read_text())["claudeAiOauth"]["accessToken"],"anna")

    @unittest.skipUnless(sys.platform=="linux","Linux Claude file store")
    def test_custom_root(self):
        root=self.claude(True)
        write(self.h/".claude.json",{"untouched":True})
        for name in ("bob","anna"):
            self.assertEqual(self.run_tool("switch",name,"--yes").returncode,0)
            self.assertEqual(json.loads((root/".claude.json").read_text())["oauthAccount"]["organizationUuid"],name)
            self.assertEqual(json.loads((root/".credentials.json").read_text())["claudeAiOauth"]["accessToken"],name)
        self.assertEqual(json.loads((self.h/".claude.json").read_text()),{"untouched":True})

    def test_interrupted_codex(self):
        write(self.r/"auth.json",codex("cam"))
        for name in ("cam","anna","bob"):
            self.assertEqual(self.run_tool("codex-account","switch",name).returncode,0)
            self.assertEqual((self.p/".current_profile").read_text().strip(),name)
            self.assertEqual(json.loads((self.r/"auth.json").read_text()),codex(name))

    def test_codex_process_lock(self):
        with (self.p/".activation.lock").open("w") as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            ps=[self.spawn("codex-account","switch",name) for name in ("bob","cam")]
            time.sleep(1)
            self.assertTrue(all(p.poll() is None for p in ps))
            self.assertEqual(json.loads((self.r/"auth.json").read_text()),codex("anna"))
        for p in ps:
            self.assertEqual(p.wait(timeout=10),0)
        active=(self.p/".current_profile").read_text().strip()
        self.assertIn(active,("bob","cam"))
        self.assertEqual(json.loads((self.r/"auth.json").read_text()),codex(active))
        for name in ("anna","bob","cam"):
            self.assertEqual(json.loads((self.p/name/"auth.json").read_text()),codex(name))

    @unittest.skipUnless(sys.platform=="linux","Linux Claude file store")
    def test_interrupted_then_rotated(self):
        # The crash can fall on either side of writing Bob's live login.
        for renewed, target in (("anna","anna"), ("anna","bob"), ("bob","anna"), ("bob","bob")):
            with self.subTest(renewed=renewed,target=target):
                root=self.claude()
                profiles=root/"profiles"
                (profiles/".switching").write_text("bob")
                fresh={"claudeAiOauth":{"accessToken":renewed+"+","refreshToken":"refresh-"+renewed+"+","expiresAt":3000}}
                write(root/".credentials.json",fresh)
                result=self.run_tool("switch",target,"--yes")
                self.assertEqual(result.returncode,0)
                self.assertEqual(json.loads((profiles/"anna/credentials.json").read_text())["claudeAiOauth"]["accessToken"],"anna")
                self.assertEqual(json.loads((profiles/"bob/credentials.json").read_text())["claudeAiOauth"]["accessToken"],"bob")
                self.assertFalse((profiles/".switching").exists())
                rescued=[f for f in profiles.glob(".recovered-*") if str(f).encode() in result.stderr]
                self.assertEqual(len(rescued),1)
                self.assertEqual(rescued[0].stat().st_mode & 0o777,0o600)
                self.assertEqual(json.loads(rescued[0].read_text()),fresh)

    def test_switch_completed_after_term(self):
        with (self.p/".activation.lock").open("w") as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            child=self.spawn("codex-account","switch","bob")
            time.sleep(.6)
            child.terminate()
            time.sleep(.1)
        self.assertEqual(child.wait(timeout=5),0)
        self.assertEqual(json.loads((self.r/"auth.json").read_text()),codex("bob"))

    def lock_during_writeback(self, seconds, stop=False, hard=False):
        self.env["HOTSEAT_SNAPSHOT_PROVIDERS"]="codex"
        tool=self.h/"codex"
        tool.write_text("#!"+sys.executable+"\n"+"""
from pathlib import Path
import json,os
root=Path(os.environ["HOME"])
path=Path(os.environ["CODEX_HOME"])/"auth.json"
data=json.loads(path.read_text())
tokens=data["tokens"]
name=tokens["account_id"]
if (root/"retry").exists():
    if tokens["refresh_token"].endswith("+"):
        (root/("usable-"+name)).touch()
else:
    tokens["refresh_token"]+="+"
    data["last_refresh"]="2027-01-01T00:00:00Z"
    path.write_text(json.dumps(data))
    (root/("spent-"+name)).touch()
""")
        if hard:
            # Stop the entire process group before the RPC returns.
            tool.write_text(tool.read_text()+"    import time; time.sleep(60)\n")
        tool.chmod(0o755)
        with (self.p/".activation.lock").open("w") as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            child=self.spawn("list","--json")
            deadline=time.monotonic()+12
            while time.monotonic()<deadline and len(list(self.h.glob("spent-*")))<3:
                time.sleep(.03)
            self.assertEqual(len(list(self.h.glob("spent-*"))),3)
            time.sleep(seconds)
            if stop:
                os.killpg(child.pid,signal.SIGKILL if hard else signal.SIGTERM)
                child.wait(timeout=7)
        child.wait(timeout=12)
        if stop:
            self.assertFalse(list(self.h.glob("codex-limits-*")))
            # The next read must restore the rotated bytes before any new request.
            (self.h/"retry").touch()
            self.run_tool("list","--json")
            self.assertEqual(len(list(self.h.glob("usable-*"))),3)
        for d in [self.r,self.p/"anna",self.p/"bob",self.p/"cam"]:
            with self.subTest(profile=d.name):
                self.assertTrue(json.loads((d/"auth.json").read_text())["tokens"]["refresh_token"].endswith("+"))

    def test_busy_ordinary(self):
        self.lock_during_writeback(4)

    def test_busy_long(self):
        self.lock_during_writeback(90)

    def test_busy_interrupted(self):
        self.lock_during_writeback(1,stop=True)

    @unittest.skipUnless(sys.platform=="linux","Linux Claude file store")
    def test_legacy_claude_identity_restored(self):
        root=self.claude()
        (root/"profiles/bob/oauthAccount.json").unlink()
        self.assertEqual(self.run_tool("switch","bob","--yes").returncode,0)
        write(self.h/".claude.json",{"oauthAccount":{"emailAddress":"bob@example.org","organizationUuid":"bob"}})
        fresh={"claudeAiOauth":{"accessToken":"bob+","refreshToken":"refresh-bob+","expiresAt":3000}}
        write(root/".credentials.json",fresh)
        self.assertEqual(self.run_tool("switch","anna","--yes").returncode,0)
        self.assertEqual(json.loads((root/"profiles/bob/credentials.json").read_text()),fresh)

    def test_missing_id_and_damaged_receipt_do_not_block_recovery(self):
        import hashlib
        # The bytes identify an older login even when Codex did not write a workspace id.
        path=self.p/"bob/auth.json"
        saved=codex("bob")
        del saved["tokens"]["account_id"]
        write(path,saved)
        directory=self.r/".hotseat-recovery"
        directory.mkdir(mode=0o700)
        broken=directory/("0"*64+"-"+"0"*64+".json")
        broken.touch(mode=0o600)
        spent=hashlib.sha256(path.read_bytes()).hexdigest()
        saved["tokens"]["refresh_token"]+="+"
        data=json.dumps(saved).encode()
        receipt=directory/(spent+"-"+hashlib.sha256(data).hexdigest()+".json")
        write(receipt,saved)
        fake=self.h/"codex"
        fake.write_text("#!"+sys.executable+"\nimport os,pathlib\np=pathlib.Path(os.environ['CODEX_HOME'])/'auth.json'\nif 'refresh-bob+' in p.read_text(): (pathlib.Path(os.environ['HOME'])/'seen').touch()\n")
        fake.chmod(0o755)
        self.env["HOTSEAT_SNAPSHOT_PROVIDERS"]="codex"
        read=self.run_tool("list","--json")
        self.assertTrue((self.h/"seen").is_file())
        self.assertIn(b"recovery",read.stderr)
        self.assertTrue(broken.exists())
        self.assertFalse(receipt.exists())
        self.assertEqual(self.run_tool("codex-account","switch","bob").returncode,0)
        self.assertEqual(json.loads((self.r/"auth.json").read_text()),saved)
        self.assertEqual(self.run_tool("codex-account","switch","anna").returncode,0)

    def test_hard_stop_before_writeback(self):
        self.lock_during_writeback(0,stop=True,hard=True)
        self.assertFalse(list(self.r.glob(".hotseat-probes/codex-limits-*")))

    @unittest.skipUnless(sys.platform=="linux","Linux Claude file store")
    def test_legacy_claude_refresh_matches_live_after_identity_confirmation(self):
        root=self.claude()
        (root/"profiles/bob/oauthAccount.json").unlink()
        self.assertEqual(self.run_tool("switch","bob","--yes").returncode,0)
        write(self.h/".claude.json",{"oauthAccount":{"emailAddress":"bob@example.org","organizationUuid":"bob"}})
        self.rotate("claude",2)
        current=json.loads((root/".credentials.json").read_text())
        self.assertEqual(current["claudeAiOauth"]["refreshToken"],"refresh-bob+")

    def test_writeback_lock_timeout_keeps_copy(self):
        with (self.p/".activation.lock").open("w") as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            self.rotate("codex",3)
            kept=list((self.r/".hotseat-recovery").glob("*.json"))
            self.assertEqual(len(kept),3)
            self.assertTrue(all(f.stat().st_mode & 0o777 == 0o600 for f in kept))
            self.assertFalse(list(self.h.glob("codex-limits-*")))

    @unittest.skipUnless(sys.platform=="linux","Linux Claude file store")
    def test_claude_term_during_renewal(self):
        root=self.claude()
        self.rotate("claude",2,delay=True)
        for alias in ("anna","bob"):
            saved=json.loads((root/"profiles"/alias/"credentials.json").read_text())
            self.assertTrue(saved["claudeAiOauth"]["refreshToken"].endswith("+"))

    def rotate(self, provider, expected, delay=False):
        self.env["HOTSEAT_SNAPSHOT_PROVIDERS"]=provider
        fake=self.h/provider
        fake.write_text("#!"+sys.executable+"\n"+"""
from pathlib import Path
import json,os,time
codex="CODEX_HOME" in os.environ
d=Path(os.environ["CODEX_HOME" if codex else "CLAUDE_CONFIG_DIR"])
path=d/("auth.json" if codex else ".credentials.json")
data=json.loads(path.read_text())
o=data["tokens" if codex else "claudeAiOauth"]
if codex:
    name=o["account_id"]
    o["refresh_token"]+="+"
    data["last_refresh"]="2027-01-01T00:00:00Z"
else:
    name=o["accessToken"]
    o["accessToken"]+="+"
    o["refreshToken"]+="+"
    o["expiresAt"]=int((time.time()+28800)*1000)
path.write_text(json.dumps(data))
(Path(os.environ["HOME"])/("spent-"+name)).touch()
time.sleep(60)
""")
        if delay:
            fake.write_text(fake.read_text().replace("path.write_text(json.dumps(data))","import signal; signal.signal(signal.SIGTERM,signal.SIG_IGN)").replace("time.sleep(60)","time.sleep(.5); path.write_text(json.dumps(data)); time.sleep(60)"))
        fake.chmod(0o755)
        process=self.spawn("list","--json")
        until=time.monotonic()+12
        while time.monotonic()<until and len(list(self.h.glob("spent-*")))<expected:
            time.sleep(.03)
        self.assertEqual(len(list(self.h.glob("spent-*"))),expected)
        os.killpg(process.pid,signal.SIGTERM)
        process.wait(timeout=7)

    def test_codex_term(self):
        self.rotate("codex",3)
        for d in [self.r,self.p/"anna",self.p/"bob",self.p/"cam"]:
            self.assertTrue(json.loads((d/"auth.json").read_text())["tokens"]["refresh_token"].endswith("+"))

    @unittest.skipUnless(sys.platform=="linux","Linux Claude file store")
    def test_claude_term(self):
        root=self.claude()
        self.rotate("claude",2)
        for file in [root/".credentials.json",root/"profiles/anna/credentials.json",root/"profiles/bob/credentials.json"]:
            self.assertTrue(json.loads(file.read_text())["claudeAiOauth"]["refreshToken"].endswith("+"))


if __name__ == "__main__":
    unittest.main(verbosity=2)
