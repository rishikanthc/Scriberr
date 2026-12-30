"""Checks for evaluation arithmetic, independent of ASR/model behavior."""
import importlib.util
import pathlib
import unittest

spec = importlib.util.spec_from_file_location('recordings', pathlib.Path(__file__).with_name('validate-recordings.py'))
metrics = importlib.util.module_from_spec(spec)
spec.loader.exec_module(metrics)


class MetricsTest(unittest.TestCase):
    def test_unicode_and_punctuation(self):
        self.assertEqual(metrics.tokens('École — STRASSE, 42!'), ['école', 'strasse', '42'])

    def test_edit_distance_counts_insert_delete_substitute(self):
        self.assertEqual(metrics.edit_distance(['a', 'b', 'c'], ['a', 'x', 'c', 'd']), 2)
        self.assertEqual(metrics.edit_distance(['a'], []), 1)
        self.assertEqual(metrics.edit_distance([], ['a', 'b']), 2)

    def test_alignment_reports_coverage_and_offset(self):
        ref = [{'word': 'one', 'start_ms': 100, 'end_ms': 300},
               {'word': 'two', 'start_ms': 400, 'end_ms': 600}]
        hyp = [{'word': 'one', 'start_ms': 300, 'end_ms': 500}]
        result = metrics.alignment(ref, hyp)
        self.assertEqual(result['matched_tokens'], 1)
        self.assertEqual(result['reference_tokens'], 2)
        self.assertEqual(result['start_error']['median_ms'], 200)


if __name__ == '__main__':
    unittest.main()
