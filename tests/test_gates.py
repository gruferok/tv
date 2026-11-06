#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Регрессии для tools/gates.py (задача 01M6Q37G803QGP4XM2EWRZC5NP).

Ключевое требование ревью 01M6Q43V / 01M6Q431:
  «Ran 0 tests» при rc=0 НЕ ДОЛЖЕН маркироваться PASS.
Плюс: rc!=0 → FAIL и итоговый код возврата 1; положительный случай с N>0 → PASS.

Тесты не зависят от локального дерева tests/: классификатор вызывается
на синтетическом выводе unittest, Go и сеть не нужны.
"""
import importlib.util
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
_spec = importlib.util.spec_from_file_location("gates_under_test", ROOT / "tools" / "gates.py")
gates = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gates)

EMPTY_OUT = "\n----------------------------------------------------------------------\nRan 0 tests in 0.000s\n\nOK\n"
POSITIVE_OUT = "\n----------------------------------------------------------------------\nRan 13 tests in 0.021s\n\nOK\n"


class TestUnittestClassification(unittest.TestCase):
    def test_empty_suite_is_skipped_not_pass(self):
        status, detail = gates.classify_unittest(0, EMPTY_OUT)
        self.assertEqual(status, "SKIPPED")
        self.assertNotEqual(status, "PASS")
        self.assertIn("Ran 0 tests", detail)

    def test_empty_suite_reason_is_explicit(self):
        _, detail = gates.classify_unittest(0, EMPTY_OUT)
        self.assertIn("НЕ подтверждено", detail)

    def test_nonzero_rc_is_fail(self):
        status, detail = gates.classify_unittest(1, "Ran 3 tests\n\nFAILED (errors=1)")
        self.assertEqual(status, "FAIL")
        self.assertIn("rc=1", detail)

    def test_nonzero_rc_forces_overall_exit_1(self):
        status, _ = gates.classify_unittest(2, "Traceback ...")
        self.assertEqual(status, "FAIL")
        self.assertEqual(gates.verdict_from([("unittest", status, "")]), 1)

    def test_fail_marker_with_rc0_is_fail(self):
        status, _ = gates.classify_unittest(0, "Ran 3 tests\n\nFAILED (failures=1)")
        self.assertEqual(status, "FAIL")

    def test_unparseable_output_is_skipped(self):
        status, detail = gates.classify_unittest(0, "внезапный вывод без счётчика")
        self.assertEqual(status, "SKIPPED")
        self.assertIn("Ran N tests", detail)

    def test_positive_suite_is_pass(self):
        status, detail = gates.classify_unittest(0, POSITIVE_OUT)
        self.assertEqual(status, "PASS")
        self.assertIn("13", detail)

    def test_pass_without_ok_marker_is_fail(self):
        status, _ = gates.classify_unittest(0, "Ran 13 tests in 0.021s")
        self.assertEqual(status, "FAIL")


class TestVerdictAndSmok(unittest.TestCase):
    def test_verdict_green_with_skips(self):
        rows = [("a", "PASS", ""), ("b", "SKIPPED", "нет go")]
        self.assertEqual(gates.verdict_from(rows), 0)

    def test_verdict_red_on_any_fail(self):
        rows = [("a", "PASS", ""), ("b", "FAIL", "rc=1"), ("c", "SKIPPED", "")]
        self.assertEqual(gates.verdict_from(rows), 1)

    def test_smok_requires_success_marker(self):
        self.assertEqual(gates.classify_smok(0, "какой-то вывод")[0], "FAIL")
        self.assertEqual(gates.classify_smok(1, "ВСЕ ЗЕЛЁНЫЕ")[0], "FAIL")
        self.assertEqual(gates.classify_smok(0, "8 проверок\nВСЕ ЗЕЛЁНЫЕ за 3.5с")[0], "PASS")


if __name__ == "__main__":
    unittest.main()
