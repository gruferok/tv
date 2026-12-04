import crypto from 'node:crypto';
import { formatErrorDetails, type Logger } from './logger.js';
import type { Job } from './types.js';

export type JobReporter = {
  progress: (fraction: number, message?: string) => void;
};

export class JobManager {
  private readonly jobs = new Map<string, Job>();
  private readonly dedupeKeys = new Map<string, string>();
  private readonly order: string[] = [];
  private readonly maxHistory: number;
  private readonly log?: Logger;

  constructor(maxHistory = 100, log?: Logger) {
    this.maxHistory = maxHistory;
    this.log = log;
  }

  public submit(
    kind: string,
    runner: (rep: JobReporter) => Promise<unknown>,
    dedupeKey?: string,
  ): string {
    const fullKey = dedupeKey ? `${kind}:${dedupeKey}` : '';
    if (fullKey) {
      const existingId = this.dedupeKeys.get(fullKey);
      const existing = existingId ? this.jobs.get(existingId) : undefined;
      if (existing && (existing.state === 'running' || existing.state === 'queued')) {
        this.log?.debug('задача дедуплицирована', { id: existing.id, kind, dedupeKey });
        return existing.id;
      }
    }

    const id = `job_${crypto.randomBytes(6).toString('hex')}`;
    const now = new Date().toISOString();
    const job: Job = {
      id,
      kind,
      state: 'running',
      progress: 0,
      message: 'запущено',
      createdAt: now,
      updatedAt: now,
    };
    this.jobs.set(id, job);
    if (fullKey) {
      this.dedupeKeys.set(fullKey, id);
    }
    this.order.push(id);
    if (this.order.length > this.maxHistory) {
      const oldest = this.order.shift();
      if (oldest) {
        this.jobs.delete(oldest);
      }
    }

    this.log?.info('задача запущена', { id, kind, ...(dedupeKey ? { dedupeKey } : {}) });

    const rep: JobReporter = {
      progress: (fraction: number, message?: string) => {
        const current = this.jobs.get(id);
        if (!current || current.state !== 'running') {
          return;
        }
        current.progress = Math.max(0, Math.min(1, fraction));
        if (message !== undefined) {
          current.message = message;
        }
        current.updatedAt = new Date().toISOString();
      },
    };

    void Promise.resolve()
      .then(() => runner(rep))
      .then((result) => {
        if (fullKey && this.dedupeKeys.get(fullKey) === id) {
          this.dedupeKeys.delete(fullKey);
        }
        const current = this.jobs.get(id);
        if (!current) {
          return;
        }
        current.state = 'done';
        current.progress = 1;
        current.message = 'готово';
        current.result = result;
        current.updatedAt = new Date().toISOString();
        this.log?.info('задача завершена', { id, kind, result });
      })
      .catch((err: unknown) => {
        if (fullKey && this.dedupeKeys.get(fullKey) === id) {
          this.dedupeKeys.delete(fullKey);
        }
        const current = this.jobs.get(id);
        if (!current) {
          return;
        }
        current.state = 'failed';
        current.error = err instanceof Error ? err.message : String(err);
        current.message = current.error;
        current.updatedAt = new Date().toISOString();
        this.log?.error('ошибка фоновой задачи', {
          id,
          kind,
          error: formatErrorDetails(err),
        });
      });

    return id;
  }

  public get(id: string): Job | undefined {
    const j = this.jobs.get(id);
    return j ? { ...j } : undefined;
  }

  public list(limit = 50): Job[] {
    return this.order
      .slice(-limit)
      .reverse()
      .map((id) => this.jobs.get(id))
      .filter((j): j is Job => Boolean(j))
      .map((j) => ({ ...j }));
  }

  public countsByState(): Record<string, number> {
    const counts: Record<string, number> = {};
    for (const j of this.jobs.values()) {
      counts[j.state] = (counts[j.state] || 0) + 1;
    }
    return counts;
  }
}
