import { t } from '../../i18n';

export const databaseEnvironments = [
  { id: 'local', label: '本地', color: '#15966c' },
  { id: 'development', label: '开发', color: '#347ad6' },
  { id: 'test', label: '测试', color: '#dc800d' },
  { id: 'production', label: '生产', color: '#d54942' },
];

export function databaseEnvironment(id?: string) {
  const environment = databaseEnvironments.find(item => item.id === id);
  return environment && { ...environment, label: t(environment.label) };
}
