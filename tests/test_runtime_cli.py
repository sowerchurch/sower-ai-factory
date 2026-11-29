import contextlib
import copy
import io
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from sower_factory import cli
from sower_factory.config import DEFAULTS


class RuntimeCliTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.cfg = copy.deepcopy(DEFAULTS)
        self.cfg.update(profile_dir=self.temp.name, state_dir=str(Path(self.temp.name) / 'state'),
                        role_file=str(Path(self.temp.name) / 'missing-role'))

    def invoke(self, *args):
        with mock.patch.object(cli.config, 'load', return_value=self.cfg), contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            return cli.main(['--config', 'unused', *args])

    def test_disabled_once_cannot_construct_jira_or_launch(self):
        with mock.patch('sower_factory.jira.Jira') as jira:
            self.assertEqual(self.invoke('once'), 2)
            jira.assert_not_called()

    def test_cancel_is_private_local_and_needs_no_jira_credentials(self):
        with mock.patch.dict('os.environ', {}, clear=True), mock.patch('sower_factory.jira.Jira') as jira:
            self.assertEqual(self.invoke('cancel', 'SOW-123'), 0)
            self.assertEqual(self.invoke('cancel', 'SOW-123'), 0)
            jira.assert_not_called()
        request = Path(self.cfg['state_dir']) / 'cancel-requests/SOW-123.json'
        self.assertEqual(request.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.invoke('cancel', '../SOW-123'), 2)

    def test_authenticated_bot_mismatch_never_dispatches(self):
        with mock.patch.object(cli.config, 'validate'), mock.patch.object(cli, '_version', return_value=True), mock.patch('sower_factory.jira.Jira') as jira, mock.patch('sower_factory.engine.Engine') as engine:
            jira.return_value.me.return_value = {'accountId': 'unexpected-account'}
            self.assertEqual(self.invoke('once'), 2)
            engine.assert_not_called()


if __name__ == '__main__':
    unittest.main()
