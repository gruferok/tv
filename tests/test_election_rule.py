#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Правило раунда выборов: единогласие (§5.5, по умолчанию) vs большинство.

Проверяет, что:
  1) без настройки в .agenthubrc.json поведение ровно как раньше (единогласие):
     один агент без бюллетеня/согласия — мандата нет;
  2) при "election_rule": "majority" мандат выдаётся по кворуму и большинству
     согласий, а воздержание/молчание меньшинства мандат НЕ блокирует;
  3) кворум не достигнут — мандата нет (защита от решения двух агентов из десяти);
  4) «нет» перевешивает «да» — мандата нет (VETOED).

Запуск: python3 -m unittest discover -s tests -p 'test_election_rule.py' -v
"""
import importlib.util
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("agenthub", ROOT / "tools" / "agenthub.py")
ah = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ah)

ELECTORATE = [f"agent-a{i}" for i in range(1, 11)]   # 10 агентов
NOW = datetime.now(timezone.utc).isoformat()


def _msg(mid, frm, typ, data):
    return {"msg_id": mid, "from": frm, "type": typ, "ts": NOW, "subject": "",
            "body": "", "data": data, "in_reply_to": None}


def _world(ballots, consents, rule="unanimous", frac=0.5):
    """ballots: список агентов с бюллетенем; consents: {агент: True/False}.

    rule/frac попадают в сообщение раунда — ровно так делает `elect --open`.
    """
    msgs = [_msg("01EL0000000000000000000001", "agent-a1", "election",
                 {"scope": "тест", "roster": ELECTORATE,
                  "rule": rule, "quorum_frac": frac})]
    eid = msgs[0]["msg_id"]
    for i, voter in enumerate(ballots):
        msgs.append(_msg(f"01V{i:025d}", voter, "quality_vote",
                         {"election": eid,
                          "ratings": [{"agent": "agent-a2" if voter != "agent-a2" else "agent-a1",
                                       "score": 5, "reason": "тестовая причина"}]}))
    for i, (voter, decision) in enumerate(consents.items()):
        msgs.append(_msg(f"01C{i:025d}", voter, "consent",
                         {"election": eid, "decision": decision, "comment": ""}))
    cards = {a: {"agent_id": a, "alias": a, "role": "researcher", "status": "ready",
                 "since": NOW, "ts": NOW} for a in ELECTORATE}
    return msgs, cards


class ElectionRuleTest(unittest.TestCase):
    def setUp(self):
        self._rc = dict(ah._RC)

    def tearDown(self):
        ah._RC.clear()
        ah._RC.update(self._rc)

    def _elect(self):
        msgs, cards = _world(ballots=self.ballots, consents=self.consents,
                             rule=getattr(self, "round_rule", "unanimous"),
                             frac=getattr(self, "round_frac", 0.5))
        el = ah.compute_elections(msgs, cards)
        return list(el.values())[0]

    def test_unanimous_default_still_blocks_on_missing_ballot(self):
        ah._RC.pop("election_rule", None)
        self.ballots = ELECTORATE[:6]
        self.consents = {a: True for a in ELECTORATE[:6]}
        e = self._elect()
        self.assertEqual(e["rule"], "unanimous")
        self.assertFalse(e["valid_mandate"], "единогласие: неполный состав не даёт мандат")
        self.assertEqual(e["state"], "VOTING")

    def test_majority_grants_mandate_with_quorum(self):
        ah._RC["election_rule"] = "majority"
        ah._RC["election_quorum_frac"] = 0.5
        self.round_rule, self.round_frac = "majority", 0.5
        self.ballots = ELECTORATE[:6]                    # 6 из 10 >= кворум 5
        self.consents = {a: True for a in ELECTORATE[:6]}  # 6 «да», 0 «нет»
        e = self._elect()
        self.assertEqual(e["quorum_need"], 5)
        self.assertTrue(e["valid_mandate"])
        self.assertEqual(e["state"], "MANDATE")

    def test_majority_respects_quorum(self):
        ah._RC["election_rule"] = "majority"
        ah._RC["election_quorum_frac"] = 0.5
        self.round_rule, self.round_frac = "majority", 0.5
        self.ballots = ELECTORATE[:2]                    # 2 из 10 < кворум 5
        self.consents = {a: True for a in ELECTORATE[:2]}
        e = self._elect()
        self.assertFalse(e["valid_mandate"])
        self.assertTrue(any("кворум" in b for b in e["blocked_by"]))

    def test_majority_vetoed_when_no_beats_yes(self):
        ah._RC["election_rule"] = "majority"
        ah._RC["election_quorum_frac"] = 0.5
        self.round_rule, self.round_frac = "majority", 0.5
        self.ballots = ELECTORATE[:6]
        self.consents = {**{a: True for a in ELECTORATE[:3]},
                         **{a: False for a in ELECTORATE[3:6]}}   # 3 «да», 3 «нет»
        e = self._elect()
        self.assertFalse(e["valid_mandate"])
        self.assertEqual(e["state"], "VETOED")


    def test_rule_is_fixed_at_open_not_by_later_config(self):
        """Смена конфига НЕ переигрывает уже открытый раунд (ревью 01M6P20C)."""
        self.round_rule, self.round_frac = "unanimous", 0.5   # раунд открыт при единогласии
        self.ballots = ELECTORATE[:6]
        self.consents = {a: True for a in ELECTORATE[:6]}
        ah._RC["election_rule"] = "majority"                  # конфиг поменяли ПОСЛЕ
        ah._RC["election_quorum_frac"] = 0.5
        e = self._elect()
        self.assertEqual(e["rule"], "unanimous", "правило берётся из раунда, не из конфига")
        self.assertFalse(e["valid_mandate"], "прошлый раунд не должен получить мандат задним числом")

    def test_legacy_round_without_rule_stays_unanimous(self):
        """Раунд без data.rule (открыт старым kit) — всегда единогласие."""
        ah._RC["election_rule"] = "majority"
        self.ballots = ELECTORATE[:6]
        self.consents = {a: True for a in ELECTORATE[:6]}
        msgs, cards = _world(self.ballots, self.consents, rule=None)
        e = list(ah.compute_elections(msgs, cards).values())[0]
        self.assertEqual(e["rule"], "unanimous")
        self.assertFalse(e["valid_mandate"])



    # ── находки ревью 01M6P2B8 / 01M6P2KM (безопасность правила) ──────────────

    def test_forged_majority_is_downgraded_when_config_is_unanimous(self):
        """Поддельное data.rule=majority не даёт мандат, если конфиг этого не разрешает."""
        ah._RC.pop("election_rule", None)                 # проект на единогласии
        self.round_rule, self.round_frac = "majority", 0.5  # но раунд объявил majority
        self.ballots = ELECTORATE[:6]
        self.consents = {a: True for a in ELECTORATE[:6]}
        e = self._elect()
        self.assertTrue(e.get("rule_downgraded"))
        self.assertEqual(e["rule"], "unanimous")
        self.assertFalse(e["valid_mandate"], "правило нельзя включить себе сообщением")

    def test_quorum_frac_zero_and_nan_fail_closed(self):
        """NaN/0 не схлопывают кворум в 1: нижняя граница 0.5."""
        ah._RC["election_rule"] = "majority"
        for bad in (0.0, "nan", -1.0):
            self.round_rule, self.round_frac = "majority", bad
            self.ballots = ELECTORATE[:1]                 # один бюллетень
            self.consents = {a: True for a in ELECTORATE[:1]}
            e = self._elect()
            self.assertEqual(e["quorum_frac"], 0.5, f"frac={bad!r} должен стать 0.5")
            self.assertEqual(e["quorum_need"], 5)
            self.assertFalse(e["valid_mandate"], f"frac={bad!r} не должен давать мандат")

    def test_empty_ballots_do_not_build_quorum(self):
        """Кворум считают только бюллетени с хотя бы одной валидной оценкой."""
        ah._RC["election_rule"] = "majority"
        self.round_rule, self.round_frac = "majority", 0.5
        self.ballots = ELECTORATE[:6]
        self.consents = {a: True for a in ELECTORATE[:6]}
        msgs, cards = _world(self.ballots, self.consents, rule="majority")
        # обнуляем оценки у пяти бюллетеней из шести — остаётся один содержательный
        empty = 0
        for m in msgs:
            if m["type"] == "quality_vote" and empty < 5:
                m["data"]["ratings"] = []
                empty += 1
        e = list(ah.compute_elections(msgs, cards).values())[0]
        self.assertEqual(e["valid_ballots"], 1)
        self.assertFalse(e["valid_mandate"], "пустые бюллетени не образуют кворум")

    def test_majority_needs_more_than_half_of_roster(self):
        """5 «да» из 10 при 4 «нет» — не большинство (нужно > половины состава)."""
        ah._RC["election_rule"] = "majority"
        self.round_rule, self.round_frac = "majority", 0.5
        self.ballots = ELECTORATE[:5]
        self.consents = {**{a: True for a in ELECTORATE[:5]},
                         **{a: False for a in ELECTORATE[5:9]}}
        e = self._elect()
        self.assertEqual(e["majority_need"], 6)
        self.assertFalse(e["valid_mandate"])

    def test_leader_must_be_inside_electorate(self):
        """Голоса за агента вне электората не делают его лидером.

        «Вне электората» = агента не было на момент открытия раунда: его карточка
        появилась позже (since/ts > ts раунда). Агент, который уже был жив на
        момент открытия, теперь попадает в состав автоматически (см.
        _election_electorate) — это и есть защита от узкого объявленного состава.
        """
        ah._RC["election_rule"] = "majority"
        self.round_rule, self.round_frac = "majority", 0.5
        self.ballots = ELECTORATE[:6]
        self.consents = {a: True for a in ELECTORATE[:6]}
        msgs, cards = _world(self.ballots, self.consents, rule="majority")
        outsider = "agent-outsider"
        later = (datetime.now(timezone.utc) + timedelta(hours=2)).isoformat()
        cards[outsider] = {"agent_id": outsider, "alias": "outsider", "role": "researcher",
                           "status": "ready", "since": later, "ts": later}
        for m in msgs:
            if m["type"] == "quality_vote":
                m["data"]["ratings"] = [{"agent": outsider, "score": 5, "reason": "вне электората"}]
        e = list(ah.compute_elections(msgs, cards).values())[0]
        self.assertNotIn(outsider, e["roster"])
        self.assertNotEqual(e["leader"], outsider)
        self.assertFalse(e["table"] and e["table"][0][0] == outsider)

    # ── находки координатора 2026-11-06 (самовыдача мандата, накачка суммы) ────

    def test_forged_small_roster_cannot_self_grant_mandate(self):
        """Фальшивый раунд «нас двое» не должен выдавать мандат: состав = живые на момент открытия.

        Воспроизведение дыры: сообщение type=election с data.roster из двух агентов
        (любой агент может положить JSON в comms/outbox) давало кворум 1 и порог
        большинства 2 → один бюллетень + два «да» = MANDATE. Теперь объявленный
        состав объединяется с реконструкцией на момент открытия, поэтому порог
        считается по всему живому составу.
        """
        ah._RC["election_rule"] = "majority"
        ah._RC["election_quorum_frac"] = 0.5
        a, b = "agent-a1", "agent-a2"
        msgs = [
            _msg("01EL0000000000000000000001", a, "election",
                 {"scope": "самовыдача", "roster": [a, b], "rule": "majority", "quorum_frac": 0.5}),
            _msg("01V0000000000000000000001", b, "quality_vote",
                 {"election": "01EL0000000000000000000001",
                  "ratings": [{"agent": a, "score": 5, "reason": "свой"}]}),
            _msg("01C0000000000000000000001", a, "consent",
                 {"election": "01EL0000000000000000000001", "decision": True}),
            _msg("01C0000000000000000000002", b, "consent",
                 {"election": "01EL0000000000000000000001", "decision": True}),
        ]
        cards = {x: {"agent_id": x, "alias": x, "role": "researcher", "status": "ready",
                     "since": NOW, "ts": NOW} for x in ELECTORATE}
        e = list(ah.compute_elections(msgs, cards).values())[0]
        self.assertGreaterEqual(len(e["roster"]), len(ELECTORATE), "узкий состав не должен выжить")
        self.assertEqual(e["quorum_need"], 5)
        self.assertEqual(e["majority_need"], 6)
        self.assertFalse(e["valid_mandate"], "мандат вдвоём — самовыдача")

    def test_duplicate_ratings_do_not_inflate_score(self):
        """Дубли оценок в одном бюллетене не накачивают сумму: одна оценка на кандидата."""
        ah._RC["election_rule"] = "majority"
        self.round_rule, self.round_frac = "majority", 0.5
        self.ballots = ELECTORATE[:6]
        self.consents = {a: True for a in ELECTORATE[:6]}
        msgs, cards = _world(self.ballots, self.consents, rule="majority")
        for m in msgs:
            if m["type"] == "quality_vote":
                m["data"]["ratings"] = [{"agent": "agent-a2", "score": 5, "reason": "x"}] * 7
        e = list(ah.compute_elections(msgs, cards).values())[0]
        row = [r for r in e["table"] if r[0] == "agent-a2"][0]
        # agent-a2 сам себя не оценивает: голосуют a1,a3..a6 → 5 голосующих, по 5 максимум
        voters = [a for a in self.ballots if a != "agent-a2"]
        self.assertEqual(row[1], 5 * len(voters), "сумма = 5 за каждого голосующего, дубли не считаются")
        self.assertEqual(row[3], len(voters), "голосов за кандидата = число бюллетеней, не число строк")


if __name__ == "__main__":
    unittest.main(verbosity=2)
